package approval

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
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
	Scan   func(context.Context, int64, int) ([]*T, error)
	Claim  func(context.Context, *T, int64) (bool, error)
	Bind   func(*T) Ref
	Frozen func(*T) []byte
	Commit func(context.Context, *T, Result) error
	Report func(error)
}

// Tick 按批回读，逐项领取后才能写入。失败时保留有界租约，由下次扫描接手。
func (j Job[T]) Tick(ctx context.Context) {
	rows, err := j.Scan(ctx, time.Now().UnixMilli(), BatchSize)
	if err != nil {
		j.Report(err)
		return
	}
	refs := make([]Ref, len(rows))
	for i, p := range rows {
		refs[i] = j.Bind(p)
	}
	batch, cancel := context.WithTimeout(ctx, 20*time.Second)
	decisions := j.Read(batch, refs)
	cancel()
	for i, p := range rows {
		if ctx.Err() != nil {
			return
		}
		call, done := context.WithTimeout(ctx, 30*time.Second)
		ok, e := j.Claim(call, p, time.Now().Add(45*time.Second).UnixMilli())
		if e == nil && ok {
			r := refs[i]
			var v Result
			if r.State == "sending" {
				v = j.Resolve(call, r, j.Frozen(p), false)
			} else {
				v = decisions[i]
			}
			e = v.Err
			unchangedReturn := r.State == "returned" && v.Receipt.GetState() == "returned" && v.Receipt.Sequence == r.Sequence
			if e == nil && !unchangedReturn {
				e = j.Commit(call, p, v)
			}
		}
		done()
		if e != nil {
			j.Report(e)
		}
	}
}

func (j Job[T]) Run(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			j.Tick(ctx)
		}
	}
}

type Callback func(context.Context, string, string, string) (bool, error)

// Start 为每个动作启动独立扫描。已启用回调的服务只注册一个工作流。
func Start(ctx context.Context, wg *sync.WaitGroup, runtime worker.Worker, jobs []func(context.Context), callbacks []Callback) error {
	if len(callbacks) > 0 {
		if runtime == nil {
			return ErrEvidence
		}
		runtime.RegisterWorkflowWithOptions(callbackWorkflow, workflow.RegisterOptions{Name: "ApprovalCallback"})
		runtime.RegisterActivityWithOptions(func(ctx context.Context, tenant, instance, record string) error {
			if tenant == "" || instance == "" || record == "" {
				return ErrEvidence
			}
			for _, cb := range callbacks {
				hit, err := cb(ctx, tenant, instance, record)
				if err != nil || hit {
					return err
				}
			}
			// 本地尚未保存实例号。仍由扫描重放原始命令。
			return ErrEvidence
		}, activity.RegisterOptions{Name: "ApplySourceDecision"})
	}
	for _, run := range jobs {
		wg.Go(func() { run(ctx) })
	}
	return nil
}

func callbackWorkflow(ctx workflow.Context, tenant, instance, node, record string) error {
	if node != "" || tenant == "" || instance == "" || record == "" {
		return temporal.NewNonRetryableApplicationError("无效审批回调", "InvalidCallback", nil)
	}
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 30 * time.Second, ScheduleToCloseTimeout: 24 * time.Hour, RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: time.Minute}})
	return workflow.ExecuteActivity(ctx, "ApplySourceDecision", tenant, instance, record).Get(ctx, nil)
}

// HandleCallback 不信任投递中的状态。仅处理当前轮已确认的实例，其他轮次由扫描兜底。
func (j Job[T]) HandleCallback(ctx context.Context, p *T, tenant, instance, record string) error {
	r := j.Bind(p)
	if !j.Callback || record == "" || instance == "" || r.Tenant != tenant || r.InstanceID != instance {
		return ErrEvidence
	}
	if !slices.Contains(ReconcileStates(), r.State) || r.State == "sending" {
		return nil
	}
	v := j.read(ctx, []Ref{r}, record)[0]
	if v.Err != nil {
		return v.Err
	}
	return j.Commit(ctx, p, v)
}

// Withdrawable 包含已退回但仍可由本人撤回的申请，已批准的待执行操作不得撤回。
func Withdrawable(state string) bool {
	return state == "sending" || state == "in_review" || state == "blocked" || state == "returned"
}
