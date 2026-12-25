package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	wf "go.temporal.io/sdk/workflow"
)

type scheduleProbe struct{}

func (scheduleProbe) Check(_ wf.Context, kind string, enabled bool) (string, error) {
	return fmt.Sprintf("%s-%t", kind, enabled), nil
}
func (p scheduleProbe) AutoSchedules() []ScheduleConfig {
	return []ScheduleConfig{
		{ID: "first", Workflow: p.Check, Cron: "CRON_TZ=Asia/Shanghai 0 3 * * *", Args: []any{"one", true}},
		{ID: "second", Workflow: p.Check, Interval: time.Hour, Args: []any{"two", false}},
	}
}
func (p scheduleProbe) RegisterScheduled(w worker.Worker) { w.RegisterWorkflow(p.Check) }

type planClient struct {
	client.ScheduleClient
	created, described []string
	exists             map[string]*client.ScheduleDescription
	readErr, writeErr  error
}
type planHandle struct {
	client.ScheduleHandle
	c  *planClient
	id string
}

func (c *planClient) GetHandle(_ context.Context, id string) client.ScheduleHandle {
	return &planHandle{c: c, id: id}
}
func (h *planHandle) Describe(context.Context) (*client.ScheduleDescription, error) {
	c := h.c
	c.described = append(c.described, h.id)
	if c.readErr != nil {
		return nil, c.readErr
	}
	if d := c.exists[h.id]; d != nil {
		return d, nil
	}
	return nil, serviceerror.NewNotFound("missing")
}
func (c *planClient) Create(_ context.Context, opt client.ScheduleOptions) (client.ScheduleHandle, error) {
	c.created = append(c.created, opt.ID)
	memo := &commonpb.Memo{Fields: map[string]*commonpb.Payload{}}
	dc := converter.GetDefaultDataConverter()
	for k, v := range opt.Memo {
		memo.Fields[k], _ = dc.ToPayload(v)
	}
	a := *opt.Action.(*client.ScheduleWorkflowAction)
	a.Workflow = "Check"
	a.Args = append([]any(nil), a.Args...)
	for i, v := range a.Args {
		a.Args[i], _ = dc.ToPayload(v)
	}
	c.exists[opt.ID] = &client.ScheduleDescription{Memo: memo, Schedule: client.Schedule{Action: &a}}
	return nil, c.writeErr
}

func TestServiceScheduleRacesAndReadback(t *testing.T) {
	plans := scheduleProbe{}.AutoSchedules()
	for _, err := range []error{nil, temporal.ErrScheduleAlreadyRunning, serviceerror.NewAlreadyExists("race"), serviceerror.NewUnavailable("lost"), context.DeadlineExceeded, io.ErrUnexpectedEOF} {
		c := &planClient{exists: map[string]*client.ScheduleDescription{}, writeErr: err}
		require.NoError(t, EnsureServiceSchedules(t.Context(), c, "q", plans))
		require.Equal(t, []string{"q-first", "q-second"}, c.created)
		require.Equal(t, []string{"q-first", "q-first", "q-second", "q-second"}, c.described)
		require.NoError(t, EnsureServiceSchedules(t.Context(), c, "q", plans))
		require.Len(t, c.created, 2)
	}
	for _, err := range []error{serviceerror.NewPermissionDenied("denied", ""), context.DeadlineExceeded, errors.New("offline")} {
		c := &planClient{readErr: err}
		require.ErrorIs(t, EnsureServiceSchedules(t.Context(), c, "q", plans), err)
		require.Empty(t, c.created)
	}
}

func TestServiceScheduleConflict(t *testing.T) {
	plans := scheduleProbe{}.AutoSchedules()
	for _, field := range []string{"owner", "type", "queue", "args", "count"} {
		t.Run(field, func(t *testing.T) {
			c := &planClient{exists: map[string]*client.ScheduleDescription{}}
			require.NoError(t, EnsureServiceSchedules(t.Context(), c, "q", plans))
			d := c.exists["q-first"]
			a := d.Schedule.Action.(*client.ScheduleWorkflowAction)
			switch field {
			case "owner":
				delete(d.Memo.Fields, MemoKeyService)
			case "type":
				a.Workflow = "foreign"
			case "queue":
				a.TaskQueue = "foreign"
			case "args":
				a.Args[0], _ = converter.GetDefaultDataConverter().ToPayload("private-value")
			case "count":
				a.Args = nil
			}
			err := EnsureServiceSchedules(t.Context(), c, "q", plans)
			require.ErrorContains(t, err, "冲突")
			require.NotContains(t, err.Error(), "private-value")
			require.Len(t, c.created, 2)
		})
	}
}

func TestServiceSchedulePreflight(t *testing.T) {
	for _, field := range []string{"duplicate", "empty", "both", "neither", "args", "count", "signature", "nil", "complex"} {
		plans := scheduleProbe{}.AutoSchedules()
		p := &plans[1]
		switch field {
		case "duplicate":
			p.ID = plans[0].ID
		case "empty":
			p.ID = ""
		case "both":
			p.Cron = "0 1 * * *"
		case "neither":
			p.Interval = 0
		case "args":
			p.Args[0] = false
		case "count":
			p.Args = nil
		case "signature":
			p.Workflow = func(context.Context, string, bool) error { return nil }
		case "nil":
			p.Workflow = nil
		case "complex":
			p.Args[1] = []int{1}
		}
		c := &planClient{}
		require.Error(t, EnsureServiceSchedules(t.Context(), c, "q", plans), field)
		require.Empty(t, c.described, field)
	}
}

func TestWorkerBeforeStartOrder(t *testing.T) {
	s := &WorkerServer{worker: &fakeWorker{}}
	var actions []int
	for i := range 3 {
		WithWorkerBeforeStart(func(context.Context) error {
			actions = append(actions, i)
			if i == 1 {
				return context.Canceled
			}
			return nil
		})(s)
	}
	require.ErrorIs(t, s.Start(t.Context()), context.Canceled)
	require.Equal(t, []int{0, 1}, actions)
}

type fakeWorker struct{ worker.Worker }

// 仅使用显式指定的隔离 Temporal。随机队列不接收任何业务任务。
func TestServiceSchedulesTemporal(t *testing.T) {
	addr := os.Getenv("OIP_TEST_TEMPORAL")
	if addr == "" {
		t.Skip("未指定隔离的 OIP_TEST_TEMPORAL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	c, err := client.DialContext(ctx, client.Options{HostPort: addr})
	require.NoError(t, err)
	defer c.Close()
	queue := fmt.Sprintf("schedule-check-%d", time.Now().UnixNano())
	sc := c.ScheduleClient()
	p := scheduleProbe{}
	plans := p.AutoSchedules()
	for _, plan := range plans {
		h := sc.GetHandle(ctx, queue+"-"+plan.ID)
		defer func() { require.NoError(t, h.Delete(ctx)) }()
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() { errs[i] = EnsureServiceSchedules(ctx, sc, queue, p.AutoSchedules()) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	h := sc.GetHandle(ctx, queue+"-first")
	require.NoError(t, h.Pause(ctx, client.SchedulePauseOptions{Note: "manual"}))
	require.NoError(t, h.Update(ctx, client.ScheduleUpdateOptions{DoUpdate: func(in client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
		s := in.Description.Schedule
		s.Spec = &client.ScheduleSpec{Intervals: []client.ScheduleIntervalSpec{{Every: 2 * time.Hour}}}
		return &client.ScheduleUpdate{Schedule: &s}, nil
	}}))
	require.NoError(t, EnsureServiceSchedules(ctx, sc, queue, plans))
	d, err := h.Describe(ctx)
	require.NoError(t, err)
	require.True(t, d.Schedule.State.Paused)
	require.Equal(t, 2*time.Hour, d.Schedule.Spec.Intervals[0].Every)
	plans[0].Args[0] = "conflict"
	require.ErrorContains(t, EnsureServiceSchedules(ctx, sc, queue, plans), "冲突")
	conflict := NewWorkerServer(c, queue, worker.Options{}, nil, WithServiceSchedules(p, plans[1]))
	require.ErrorContains(t, conflict.Start(ctx), "重复")
	require.NoError(t, conflict.Stop(ctx))
	srv := NewWorkerServer(c, queue, worker.Options{}, nil, WithServiceSchedules(p))
	for _, fn := range srv.beforeStart {
		require.NoError(t, fn(ctx))
	}
	require.NoError(t, srv.worker.Start())
	defer srv.worker.Stop()
	h = sc.GetHandle(ctx, queue+"-second")
	require.NoError(t, h.Trigger(ctx, client.ScheduleTriggerOptions{}))
	require.Eventually(t, func() bool {
		d, err = h.Describe(ctx)
		return err == nil && len(d.Info.RecentActions) > 0
	}, 15*time.Second, 200*time.Millisecond)
	a := d.Info.RecentActions[len(d.Info.RecentActions)-1].StartWorkflowResult
	var result string
	require.NoError(t, c.GetWorkflow(ctx, a.WorkflowID, "").Get(ctx, &result))
	require.Equal(t, "two-false", result)
}
