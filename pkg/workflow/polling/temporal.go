package polling

import (
	"context"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	wf "go.temporal.io/sdk/workflow"
)

const roundTimeout = 45 * time.Second

// Execute 每轮只安排一次 Activity，失败由下一次巡检从业务库重新发现，不堆叠整批重试。
func Execute(ctx wf.Context, handler any) error {
	ctx = wf.WithActivityOptions(ctx, wf.ActivityOptions{
		ScheduleToCloseTimeout: time.Minute,
		StartToCloseTimeout:    50 * time.Second,
		HeartbeatTimeout:       20 * time.Second,
		RetryPolicy:            &temporal.RetryPolicy{MaximumAttempts: 1},
		WaitForCancellation:    true,
	})
	return wf.ExecuteActivity(ctx, handler).Get(ctx, nil)
}

// RunActivity 只在本次 Activity 生命周期内心跳，用于感知取消和 Worker 失联。
// 不记录明细，不将请求、游标或计数结果传回 Workflow。
func RunActivity[T any](ctx context.Context, opt Options, factory func() Source[T]) (err error) {
	defer func() {
		if recover() != nil {
			err = ErrSource
		}
	}()
	activity.RecordHeartbeat(ctx)
	ctx, cancel := context.WithTimeout(ctx, roundTimeout)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	defer func() { cancel(); <-stopped }()
	summary, err := Run(ctx, opt, factory())
	if err != nil || summary.Completed > 0 {
		activity.GetLogger(ctx).Info("轮询结束", "completed", summary.Completed, "failed", summary.Failed, "duplicates", summary.Duplicates, "err", err)
	}
	return err
}
