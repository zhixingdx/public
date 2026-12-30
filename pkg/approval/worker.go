package approval

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

func ActiveStates() []string   { return []string{"sending", "in_review", "blocked", "approved"} }
func Active(state string) bool { return slices.Contains(ActiveStates(), state) }

// ReconcileStates 包含仍可关闭的退回单。退回不占用业务资源，但须继续核对撤回、终止与过期。
func ReconcileStates() []string { return append(ActiveStates(), "returned") }

// SupersededRetryAt 在新补正轮事务中停止原行扫描，历史状态与票据保持不变。
const SupersededRetryAt int64 = math.MaxInt64

// ReturnUpdate 仅接受同轮退回后的状态推进，防止迟到的审核中或批准回执复活旧轮。
func ReturnUpdate(state string) bool {
	return state == "returned" || state == "withdrawn" || state == "expired" || state == "terminated"
}

// Job 将领域校验、短事务和存储操作留给来源服务。Scan 不持锁，Claim 按原租约和命令条件更新。
type Job[T any] struct {
	Source
	Scan       func(context.Context, int64, int) ([]*T, error)
	Claim      func(context.Context, *T, int64) (bool, error)
	Reschedule func(context.Context, *T, int64) (bool, error)
	Next       func(context.Context) (int64, error)
	Bind       func(*T) Ref
	Recover    func(context.Context, *T) error
	Frozen     func(*T) []byte
	Commit     func(context.Context, *T, Result) error
	Report     func(error)
}

// Withdrawable 包含已退回但仍可由本人撤回的申请，已批准的待执行操作不得撤回。
func Withdrawable(state string) bool {
	return state == "sending" || state == "in_review" || state == "blocked" || state == "returned"
}

// RecheckAt 使用毫秒。批准后尚未获执行许可也要继续快查，退回后仍可关闭。
func RecheckAt(state string, now time.Time) int64 {
	switch state {
	case "sending", "in_review", "approved":
		return now.Add(5 * time.Second).UnixMilli()
	case "blocked", "returned":
		return now.Add(30 * time.Second).UnixMilli()
	default:
		return 0
	}
}

type claimKey struct{}

// ClaimValid 由业务事务锁内重读后调用。前台同步请求沿用本轮命令和领域校验。
func ClaimValid(ctx context.Context, retryAt int64) bool {
	lease, ok := ctx.Value(claimKey{}).(int64)
	return !ok || lease == retryAt && lease > time.Now().UnixMilli()
}

func nextDue(ctx context.Context, next func(context.Context) (int64, error)) (time.Time, error) {
	if next == nil {
		return time.Time{}, nil
	}
	ms, err := next(ctx)
	if err != nil || ms == 0 {
		return time.Time{}, err
	}
	return time.UnixMilli(ms), nil
}

func (j Job[T]) Tick(ctx context.Context) {
	if _, err := j.Advance(ctx); err != nil {
		j.Report(err)
	}
}

// 每条记录独立领取、独立事务。限制同一动作的并发数，避免慢租户占住整批或耗尽连接池。
// 回调只读写当前行，按原下标收集结果。错误由调用方串行报告。
const rowConcurrency = 8

func forRows(n int, work func(int) error) []error {
	errs := make([]error, n)
	var cursor atomic.Int32
	var wg sync.WaitGroup
	for range min(n, rowConcurrency) {
		wg.Go(func() {
			for {
				i := int(cursor.Add(1)) - 1
				if i >= n {
					return
				}
				errs[i] = runRow(work, i)
			}
		})
	}
	wg.Wait()
	return errs
}

func runRow(work func(int) error, i int) (err error) {
	defer func() {
		// 工作协程中的异常不能越过 Activity 的恢复边界或泄露请求内容。
		if recover() != nil {
			err = errors.New("审批记录推进异常")
		}
	}()
	return work(i)
}

// Advance 先领取再分租户回读。连接失败或证据不足时不修改业务结论，租约到期后重新领取。
func (j Job[T]) Advance(ctx context.Context) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	now := time.Now()
	rows, err := j.Scan(ctx, now.UnixMilli(), BatchSize)
	if err != nil {
		return time.Time{}, err
	}
	until := now.Add(45 * time.Second).UnixMilli()
	ctx = context.WithValue(ctx, claimKey{}, until)
	owned := make([]bool, len(rows))
	claims := forRows(len(rows), func(i int) error {
		ok, e := j.Claim(ctx, rows[i], until)
		owned[i] = ok && e == nil
		return e
	})
	claimed := make([]*T, 0, len(rows))
	refs := make([]Ref, 0, len(rows))
	for i, row := range rows {
		if owned[i] {
			claimed = append(claimed, row)
			refs = append(refs, j.Bind(row))
		}
	}
	// 为未处理行的 CAS 释放和下一次到期查询预留时间，慢行不能反复占住整页。
	processing, finish := context.WithTimeout(ctx, 24*time.Second)
	defer finish()
	batch, stop := context.WithTimeout(processing, 12*time.Second)
	results := j.Read(batch, refs)
	stop()
	var changed atomic.Bool
	updates := forRows(len(claimed), func(i int) error {
		row := claimed[i]
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if processing.Err() != nil {
			if j.Reschedule != nil {
				_, e := j.Reschedule(ctx, row, time.Now().UnixMilli())
				return e
			}
			return nil
		}
		call, done := context.WithTimeout(processing, 5*time.Second)
		defer done()
		r, v := refs[i], results[i]
		var e error
		switch {
		case j.Recover != nil && r.InstanceID == "" && r.State != "sending":
			e = j.Recover(call, row)
			if e == nil {
				changed.Store(true)
			}
		default:
			if r.State == "sending" {
				v = j.Resolve(call, r, j.Frozen(row), false)
			}
			e = v.Err
			if e == nil {
				if r.State != "approved" && r.State == v.Receipt.State && v.Receipt.Sequence == r.Sequence && j.Reschedule != nil {
					_, e = j.Reschedule(call, row, RecheckAt(r.State, time.Now()))
				} else {
					e = j.Commit(call, row, v)
					if e == nil && v.Apply {
						changed.Store(true)
					}
				}
			}
		}
		return e
	})
	for _, err := range updates {
		if err != nil {
			j.Report(err)
		}
	}
	if ctx.Err() != nil {
		return time.Time{}, ctx.Err()
	}
	if err := errors.Join(claims...); err != nil {
		return time.Time{}, err
	}
	if changed.Load() {
		return relatedWork, nil
	}
	return nextDue(ctx, j.Next)
}

// Claimed 标识后台核对，以便两阶段生效在中间事务中保留原租约。
func Claimed(ctx context.Context) bool { _, ok := ctx.Value(claimKey{}).(int64); return ok }
