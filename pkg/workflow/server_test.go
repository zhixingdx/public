package workflow_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/workflow"
)

func TestBackgroundServerImplementsKratosTransportLifecycle(t *testing.T) {
	var stopped atomic.Int32
	bg := workflow.NewBackgroundServer(func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}, func() {
		stopped.Add(1)
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- bg.Start(ctx)
	}()

	time.Sleep(20 * time.Millisecond)
	require.NoError(t, bg.Stop(context.Background()))
	require.NoError(t, bg.Stop(context.Background()))
	cancel()

	require.NoError(t, <-done)
	require.Equal(t, int32(1), stopped.Load())
	require.Equal(t, "shared-task", workflow.ResolveTaskQueue(&config.Config{}, "shared-task"))
}
