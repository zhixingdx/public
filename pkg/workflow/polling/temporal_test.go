package polling

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	wf "go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/proto"
)

type temporalProbe struct {
	block   bool
	started chan struct{}
	stopped chan struct{}
	count   atomic.Int32
}

func (p *temporalProbe) Poll(ctx wf.Context) error { return Execute(ctx, p.Activity) }
func (p *temporalProbe) Activity(ctx context.Context) error {
	return RunActivity(ctx, Options{BatchSize: 100, Concurrency: 1, PerTenant: 1, ItemTimeout: 35 * time.Second}, p.source)
}
func (p *temporalProbe) source() Source[string] {
	return Source[string]{
		List: func(context.Context, int) ([]Item[string], error) {
			var names []string
			for i := range 100 {
				names = append(names, fmt.Sprintf("a%d", i))
			}
			return tasks(names...), nil
		},
		Process: func(ctx context.Context, _ string) error {
			if p.count.Add(1) == 1 && p.block {
				close(p.started)
				<-ctx.Done()
				close(p.stopped)
				return ctx.Err()
			}
			return nil
		},
	}
}

// 批次大小不能改变 Workflow 的命令数或把候选写入事件。取消必须传到执行中的条目。
func TestTemporalPolling(t *testing.T) {
	addr := os.Getenv("OIP_TEST_TEMPORAL")
	if addr == "" {
		t.Skip("需指定隔离 Temporal")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	c, err := client.DialContext(ctx, client.Options{HostPort: addr})
	require.NoError(t, err)
	defer c.Close()
	for _, block := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", block), func(t *testing.T) {
			queue := fmt.Sprintf("poll-probe-%d", time.Now().UnixNano())
			p := &temporalProbe{block: block, started: make(chan struct{}), stopped: make(chan struct{})}
			w := worker.New(c, queue, worker.Options{MaxHeartbeatThrottleInterval: time.Second})
			w.RegisterWorkflow(p.Poll)
			w.RegisterActivity(p.Activity)
			require.NoError(t, w.Start())
			defer w.Stop()
			run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: queue, TaskQueue: queue, WorkflowExecutionTimeout: time.Minute}, p.Poll)
			require.NoError(t, err)
			if block {
				select {
				case <-p.started:
				case <-time.After(15 * time.Second):
					t.Fatal("未启动")
				}
				require.NoError(t, c.CancelWorkflow(ctx, run.GetID(), run.GetRunID()))
				select {
				case <-p.stopped:
				case <-time.After(15 * time.Second):
					t.Fatal("心跳未传达取消")
				}
				require.Error(t, run.Get(ctx, nil))
				require.EqualValues(t, 1, p.count.Load())
				return
			}
			require.NoError(t, run.Get(ctx, nil))
			require.EqualValues(t, 100, p.count.Load())
			it := c.GetWorkflowHistory(ctx, run.GetID(), run.GetRunID(), false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
			var scheduled, completed, events, size int
			for it.HasNext() {
				e, err := it.Next()
				require.NoError(t, err)
				events++
				size += proto.Size(e)
				if a := e.GetActivityTaskScheduledEventAttributes(); a != nil {
					scheduled++
					require.Empty(t, a.GetInput().GetPayloads())
				}
				if a := e.GetActivityTaskCompletedEventAttributes(); a != nil {
					completed++
					require.Empty(t, a.GetResult().GetPayloads())
				}
			}
			require.Equal(t, 1, scheduled)
			require.Equal(t, 1, completed)
			t.Logf("处理 100 项共 %d 个事件，事件 protobuf 合计 %d 字节，Activity 输入与结果均为空", events, size)
		})
	}
}
