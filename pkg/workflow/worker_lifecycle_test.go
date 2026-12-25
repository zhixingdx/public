package workflow

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/worker"
)

type lifecycleWorker struct {
	worker.Worker
	start func() error
	stop  func()
}

func (w *lifecycleWorker) Start() error { return w.start() }
func (w *lifecycleWorker) Stop()        { w.stop() }

func awaitWorker(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case e := <-done:
		return e
	case <-time.After(2 * time.Second):
		t.Fatal("Worker 未随 Stop 结束")
		return nil
	}
}

func TestKratosWorkerStop(t *testing.T) {
	boot := make(chan struct{})
	var stopped, cleaned atomic.Int32
	s := &WorkerServer{worker: &lifecycleWorker{
		start: func() error { close(boot); return nil },
		stop:  func() { stopped.Add(1) },
	}}
	WithWorkerAfterStop(func() { cleaned.Store(stopped.Load()) })(s)
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	app := kratos.New(kratos.Context(parent), kratos.Server(s))
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	select {
	case <-boot:
	case <-time.After(2 * time.Second):
		t.Fatal("Worker 没有启动")
	}
	require.NoError(t, app.Stop())
	require.NoError(t, awaitWorker(t, done))
	require.NoError(t, parent.Err())
	require.NoError(t, s.Stop(t.Context()))
	require.EqualValues(t, 1, stopped.Load())
	require.EqualValues(t, 1, cleaned.Load())
}

func TestWorkerStoppedDuringStartup(t *testing.T) {
	for _, phase := range []string{"before", "hook", "starting", "failed", "context"} {
		t.Run(phase, func(t *testing.T) {
			var starts, stops, closes atomic.Int32
			errSetup := errors.New("test startup failure")
			started, release := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w := &lifecycleWorker{
				start: func() error {
					starts.Add(1)
					close(started)
					if phase == "failed" {
						return errSetup
					}
					if phase == "starting" {
						<-release
					}
					return nil
				},
				stop: func() { stops.Add(1) },
			}
			s := &WorkerServer{worker: w}
			WithWorkerAfterStop(func() { closes.Add(1) })(s)
			if phase == "hook" {
				WithWorkerBeforeStart(func(ctx context.Context) error {
					close(started)
					<-ctx.Done()
					return ctx.Err()
				})(s)
			}
			if phase == "before" {
				require.NoError(t, s.Stop(ctx))
			}
			done := make(chan error, 1)
			go func() { done <- s.Start(ctx) }()
			if phase != "before" {
				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("未到达预期启动阶段")
				}
			}
			if phase == "context" {
				cancel()
				require.NoError(t, awaitWorker(t, done))
			}
			var calls sync.WaitGroup
			for range 4 {
				calls.Go(func() { _ = s.Stop(t.Context()) })
			}
			if phase == "starting" {
				close(release)
			}
			if phase != "context" {
				e := awaitWorker(t, done)
				switch phase {
				case "hook":
					require.ErrorIs(t, e, context.Canceled)
				case "failed":
					require.ErrorIs(t, e, errSetup)
				default:
					require.NoError(t, e)
				}
			}
			calls.Wait()
			if phase == "before" || phase == "hook" {
				require.Zero(t, starts.Load())
			} else {
				require.EqualValues(t, 1, starts.Load())
			}
			if phase == "context" || phase == "starting" {
				require.EqualValues(t, 1, stops.Load())
			} else {
				require.Zero(t, stops.Load())
			}
			require.EqualValues(t, 1, closes.Load())
		})
	}
}
