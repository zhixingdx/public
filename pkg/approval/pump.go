package approval

import (
	"context"
	"errors"
	"time"

	enum "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// Work 只推进一批本地记录，返回下一次到期时间。零值表示没有待处理项。
type Work func(context.Context) (time.Time, error)

type Pump struct {
	client client.Client
	queue  string
	jobs   []Work
}

// relatedWork 表示本批可能写入了新的关联工作。普通分页只续跑当前批次。
var relatedWork = time.UnixMilli(-1)

const approvalSignal = "approval-local-change"

func NewPump(cl client.Client, queue string, jobs ...Work) *Pump {
	return &Pump{client: cl, queue: queue, jobs: jobs}
}

func (p *Pump) Register(w worker.Worker) {
	w.RegisterWorkflow(p.DrainApprovals)
	w.RegisterActivity(p.AdvanceApprovals)
	w.RegisterActivity(p.Wake)
}

// Wake 只发送给本来源。实例、审批材料、执行权和进度均不经过信号。
func (p *Pump) Wake(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	id := p.queue + "/approval-reconcile"
	_, err := p.client.SignalWithStartWorkflow(ctx, id, approvalSignal, len(p.jobs), client.StartWorkflowOptions{
		ID: id, TaskQueue: p.queue, WorkflowIDReusePolicy: enum.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, p.DrainApprovals, len(p.jobs))
	if err != nil {
		return errors.New("本服务审批核对唤醒失败")
	}
	return nil
}

func approvalActivity(ctx workflow.Context) workflow.Context {
	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 35 * time.Second, ScheduleToCloseTimeout: 80 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2, InitialInterval: time.Second},
	})
}

// Maintain 由本服务分钟计划调用，覆盖提交后未发出信号、Worker 重启等情况。
func (p *Pump) Maintain(ctx workflow.Context) error {
	return workflow.ExecuteActivity(approvalActivity(ctx), p.Wake).Get(ctx, nil)
}

func (p *Pump) AdvanceApprovals(ctx context.Context, index int) (time.Time, error) {
	if index < 0 || index >= len(p.jobs) {
		return time.Time{}, ErrEvidence
	}
	select {
	case <-activity.GetWorkerStopChannel(ctx):
		return time.Time{}, errors.New("审批领取已暂停")
	default:
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	next, err := p.jobs[index](ctx)
	if err != nil {
		return time.Time{}, errors.New("审批核对批次失败")
	}

	return next, nil
}

// DrainApprovals 每个动作和回报各有一个独立的在途批次。慢回报不能拖住决定核对。
// 序号只在本服务内部定位处理函数。批次数随启动参数写入历史，重放不读取本机配置。
func (p *Pump) DrainApprovals(ctx workflow.Context, count int) error {
	if count < 1 || count > 128 {
		return ErrEvidence
	}
	ctx = approvalActivity(ctx)
	signals := workflow.GetSignalChannel(ctx, approvalSignal)
	type lane struct {
		running workflow.Future
		next    time.Time
		ready   bool
	}
	lanes := make([]lane, count)
	wake := func() {
		for i := range lanes {
			lanes[i].ready = true
		}
	}
	wake()
	desired := count
	var size int
	receive := func() {
		if size > 0 && size <= 128 {
			desired = size
		}
		wake()
	}
	for {
		for signals.ReceiveAsync(&size) {
			receive()
		}
		info := workflow.GetInfo(ctx)
		renew := desired != count || info.GetContinueAsNewSuggested() || info.GetCurrentHistoryLength() >= 2048 || info.GetCurrentHistorySize() >= 1<<20
		sel := workflow.NewSelector(ctx)
		var due time.Time
		running := false
		now := workflow.Now(ctx)
		for i := range lanes {
			l := &lanes[i]
			if l.running == nil && !renew && (l.ready || !l.next.IsZero() && !l.next.After(now)) {
				l.ready = false
				l.running = workflow.ExecuteActivity(ctx, p.AdvanceApprovals, i)
			}
			if l.running != nil {
				running = true
				sel.AddFuture(l.running, func(f workflow.Future) {
					l.running = nil
					l.next = time.Time{}
					if err := f.Get(ctx, &l.next); err != nil {
						l.next = workflow.Now(ctx).Add(5 * time.Second)
					} else if l.next.Equal(relatedWork) {
						// 可能刚在业务事务中追加执行回执，已在途的回报批次也须再查一次。
						wake()
					}
				})
			} else if !l.next.IsZero() && (due.IsZero() || l.next.Before(due)) {
				due = l.next
			}
		}
		if !running {
			if renew {
				return workflow.NewContinueAsNewError(ctx, p.DrainApprovals, desired)
			}
			if due.IsZero() {
				return nil
			}
		}
		sel.AddReceive(signals, func(ch workflow.ReceiveChannel, _ bool) { ch.Receive(ctx, &size); receive() })
		wait, cancel := workflow.WithCancel(ctx)
		if !renew && !due.IsZero() {
			sel.AddFuture(workflow.NewTimer(wait, due.Sub(now)), func(workflow.Future) {})
		}
		sel.Select(ctx)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}
