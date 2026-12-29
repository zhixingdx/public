package audit

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// 指标只使用固定分类。租户、对象、事件正文和底层错误均不能作为标签。
type runtimeMetrics struct {
	delivery metric.Int64Counter
	age      metric.Float64Histogram
	failures metric.Int64Counter
	replay   metric.Int64Counter
	lock     metric.Float64Histogram
}

func newRuntimeMetrics(meter metric.Meter) runtimeMetrics {
	var m runtimeMetrics
	m.delivery, _ = meter.Int64Counter("audit_outbox_events")
	m.age, _ = meter.Float64Histogram("audit_outbox_age", metric.WithUnit("s"))
	m.failures, _ = meter.Int64Counter("audit_failures")
	m.replay, _ = meter.Int64Counter("audit_confirmation_replays")
	m.lock, _ = meter.Float64Histogram("audit_delete_lock_duration", metric.WithUnit("s"))
	return m
}

// failure 仅允许低基数的固定失败阶段。
func (m runtimeMetrics) failure(stage string) {
	if m.failures == nil {
		return
	}
	switch stage {
	case "prepare", "cache", "enqueue", "claim", "ack", "append", "projection", "conflict":
	default:
		stage = "capture"
	}
	m.failures.Add(context.Background(), 1, metric.WithAttributes(attribute.String("stage", stage)))
}

// delivered 区分确认、稍后重试和超过云接收窗口的保留记录。
func (m runtimeMetrics) delivered(ctx context.Context, result string, n int) {
	if m.delivery != nil {
		m.delivery.Add(ctx, int64(n), metric.WithAttributes(attribute.String("result", result)))
	}
}

// BeginDeleteLock 在锁定有效行后调用。提交或回滚结束时关闭，排除提交后的远程确认。
func (r *Runtime) BeginDeleteLock(ctx context.Context) func() {
	if r == nil || r.metrics.lock == nil {
		return func() {}
	}
	start := time.Now()
	return sync.OnceFunc(func() {
		r.metrics.lock.Record(ctx, time.Since(start).Seconds())
	})
}

// 只有成功领取的补投才进入计数，包含确认后清理租约的结果。
func (m runtimeMetrics) replayed(ctx context.Context, restore bool, err error) {
	if m.replay == nil {
		return
	}
	action := "delete"
	if restore {
		action = "restore"
	}
	m.replay.Add(ctx, 1, metric.WithAttributes(attribute.String("action", action), attribute.Bool("success", err == nil)))
}
