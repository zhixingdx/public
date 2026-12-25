package polling

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"go.temporal.io/sdk/testsuite"
	wf "go.temporal.io/sdk/workflow"
	grpcmeta "google.golang.org/grpc/metadata"
)

func testOptions() Options {
	return Options{BatchSize: 100, Concurrency: 4, PerTenant: 2, ItemTimeout: time.Second}
}

func TestTenantContext(t *testing.T) {
	type secretKey struct{}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ctx = context.WithValue(ctx, secretKey{}, "secret")
	ctx = metadata.NewServerContext(ctx, metadata.Metadata{"authorization": {"secret"}, meta.TenantIDHeader: {"stale", "other"}})
	ctx = metadata.NewClientContext(ctx, metadata.Metadata{"authorization": {"secret"}})
	ctx = grpcmeta.NewIncomingContext(ctx, grpcmeta.Pairs("authorization", "secret"))
	ctx = grpcmeta.NewOutgoingContext(ctx, grpcmeta.Pairs("authorization", "secret"))
	for _, tc := range [][2]string{{"0", "default"}, {"r:demo", "default"}, {"a", ""}, {"a", " default"}, {"a", "INVALID"}, {"", "default"}, {"t\n", "default"}} {
		_, err := TenantContext(ctx, tc[0], tc[1])
		require.Error(t, err)
	}
	scoped, err := TenantContext(ctx, "new", "alpha")
	require.NoError(t, err)
	require.Nil(t, scoped.Value(secretKey{}))
	tenant, err := meta.GetTenantID(scoped)
	require.NoError(t, err)
	require.Equal(t, "new", tenant)
	realm, realmErr := meta.GetRealm(scoped)
	require.Nil(t, realmErr)
	require.Equal(t, "alpha", realm)
	md, _ := metadata.FromServerContext(scoped)
	require.Len(t, md, 2)
	_, ok := metadata.FromClientContext(scoped)
	require.False(t, ok)
	_, ok = grpcmeta.FromIncomingContext(scoped)
	require.False(t, ok)
	_, ok = grpcmeta.FromOutgoingContext(scoped)
	require.False(t, ok)
	original, _ := metadata.FromServerContext(ctx)
	require.Equal(t, []string{"stale", "other"}, original.Values(meta.TenantIDHeader))
	end, _ := ctx.Deadline()
	actual, _ := scoped.Deadline()
	require.Equal(t, end, actual)
	cancel()
	require.ErrorIs(t, scoped.Err(), context.Canceled)
}

func tasks(names ...string) []Item[string] {
	var items []Item[string]
	for _, name := range names {
		items = append(items, Item[string]{TenantID: name[:1], Realm: "default", Key: name[1:], Value: name})
	}
	return items
}

func TestOrderAndIsolation(t *testing.T) {
	opt := testOptions()
	opt.Concurrency = 1
	opt.PerTenant = 1
	var got []string
	advanced := false
	report, err := Run(t.Context(), opt, Source[string]{
		List: func(_ context.Context, n int) ([]Item[string], error) {
			require.Equal(t, opt.BatchSize, n)
			return tasks("a1", "a2", "a3", "b1", "c1", "c1", "c2", "0invalid"), nil
		},
		Process: func(ctx context.Context, v string) error {
			id, _ := meta.GetTenantID(ctx)
			got = append(got, id+v[1:])
			switch v {
			case "a1":
				return errors.New("private")
			case "b1":
				panic("private")
			}
			return nil
		},
		Advance: func(context.Context) error { advanced = true; return nil },
	})
	require.ErrorIs(t, err, ErrItems)
	require.NotContains(t, err.Error(), "private")
	require.True(t, advanced)
	require.Equal(t, []string{"a1", "b1", "c1", "a2", "c2", "a3"}, got)
	require.Equal(t, Summary{Completed: 4, Failed: 3, Duplicates: 1}, report)
}

func TestBoundsAndProgress(t *testing.T) {
	opt := testOptions()
	var names []string
	for i := range 96 {
		names = append(names, fmt.Sprintf("%c%d", 'a'+i/32, i))
	}
	var mu sync.Mutex
	active := map[string]int{}
	total, most, mostTenant := 0, 0, 0
	barrier := make(chan struct{})
	summary, err := Run(t.Context(), opt, Source[string]{
		List: func(context.Context, int) ([]Item[string], error) { return tasks(names...), nil },
		Process: func(ctx context.Context, name string) error {
			k := name[:1]
			mu.Lock()
			total++
			active[k]++
			most = max(total, most)
			mostTenant = max(active[k], mostTenant)
			if total == opt.Concurrency && barrier != nil {
				close(barrier)
				barrier = nil
			}
			wait := barrier
			mu.Unlock()
			if wait != nil {
				select {
				case <-wait:
				case <-ctx.Done():
				}
			}
			mu.Lock()
			active[k]--
			total--
			mu.Unlock()
			return nil
		},
	})
	require.NoError(t, err)
	require.Equal(t, len(names), summary.Completed)
	require.Equal(t, opt.Concurrency, most)
	require.LessOrEqual(t, mostTenant, opt.PerTenant)
}

func TestCancellationAndTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opt := testOptions()
	opt.Concurrency, opt.PerTenant = 1, 1
	var entered atomic.Int32
	src := Source[string]{
		List: func(context.Context, int) ([]Item[string], error) { return tasks("a1", "a2", "b1"), nil },
		Process: func(ctx context.Context, _ string) error {
			entered.Add(1)
			cancel()
			<-ctx.Done()
			return nil
		},
		Advance: func(context.Context) error { t.Fatal("取消后不得跳过未处理项"); return nil },
	}
	_, err := Run(ctx, opt, src)
	require.ErrorIs(t, err, context.Canceled)
	require.EqualValues(t, 1, entered.Load())
	opt.ItemTimeout = 10 * time.Millisecond
	src.Process = func(ctx context.Context, _ string) error { <-ctx.Done(); return nil }
	src.Advance = nil
	stats, err := Run(t.Context(), opt, src)
	require.ErrorIs(t, err, ErrItems)
	require.Equal(t, 3, stats.Failed)
	opt.BatchSize = 1
	_, err = Run(t.Context(), opt, src)
	require.ErrorIs(t, err, ErrSource)
	opt.PerTenant = 0
	_, err = Run(t.Context(), opt, src)
	require.ErrorIs(t, err, ErrOptions)
}

func TestScopeConflictAndAdvanceFailure(t *testing.T) {
	rows := tasks("a1", "a1")
	rows[1].Realm = "another"
	var executed atomic.Int32
	source := Source[string]{
		List:    func(context.Context, int) ([]Item[string], error) { return rows, nil },
		Process: func(context.Context, string) error { executed.Add(1); return nil },
		Advance: func(context.Context) error { return errors.New("private") },
	}
	_, err := Run(t.Context(), testOptions(), source)
	require.ErrorIs(t, err, ErrSource)
	require.Zero(t, executed.Load())
	rows = rows[:1]
	_, err = Run(t.Context(), testOptions(), source)
	require.ErrorIs(t, err, ErrAdvance)
	require.EqualValues(t, 1, executed.Load())
}

func probeActivity(ctx context.Context) error {
	return RunActivity(ctx, testOptions(), func() Source[string] {
		return Source[string]{
			List:    func(context.Context, int) ([]Item[string], error) { return nil, errors.New("private") },
			Process: func(context.Context, string) error { return nil },
		}
	})
}

func probeWorkflow(ctx wf.Context) error { return Execute(ctx, probeActivity) }

func TestFailedBatchDoesNotLeak(t *testing.T) {
	env := (&testsuite.WorkflowTestSuite{}).NewTestWorkflowEnvironment()
	env.RegisterActivity(probeActivity)
	env.ExecuteWorkflow(probeWorkflow)
	err := env.GetWorkflowError()
	require.ErrorContains(t, err, ErrSource.Error())
	require.False(t, strings.Contains(err.Error(), "private"))
}
