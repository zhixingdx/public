package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	wf "go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/proto"
)

// ScheduledService 由服务级生成文件实现。已有 AutoRegister 负责的入口不重复注册。
type ScheduledService interface {
	AutoSchedules() []ScheduleConfig
	RegisterScheduled(worker.Worker)
}

// WithServiceSchedules 在 Worker 启动前校验并补建本服务计划。手写计划通过 extra 合并，
// 其 Workflow 和 Activity 由服务自行注册。计划不可用时向宿主返回错误。
func WithServiceSchedules(service ScheduledService, extra ...ScheduleConfig) WorkerServerOption {
	return func(s *WorkerServer) {
		service.RegisterScheduled(s.worker)
		WithWorkerBeforeStart(func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			plans := append(service.AutoSchedules(), extra...)
			return EnsureServiceSchedules(ctx, s.client.ScheduleClient(), s.taskQueue, plans)
		})(s)
	}
}

// EnsureServiceSchedules 先对整份清单做本地检查，再按 ID 只读核对或补建。
// queue 同时是本服务的计划前缀和所有者标记，与 scheduleOptions 约定一致。
func EnsureServiceSchedules(ctx context.Context, sc client.ScheduleClient, queue string, plans []ScheduleConfig) error {
	return ensureSchedules(ctx, sc, queue, plans, servicePlans)
}

// scheduleSource 区分生成计划和手写启动计划已有的参数范围、创建失败策略。
type scheduleSource uint8

const (
	servicePlans scheduleSource = iota
	startupPlans
)

// ensureSchedules 两种来源共用整批预检、只读回查和冲突判定，任何一项不匹配都阻止该 Worker 启动。
func ensureSchedules(ctx context.Context, sc client.ScheduleClient, queue string, plans []ScheduleConfig, source scheduleSource) error {
	if queue == "" || strings.TrimSpace(queue) != queue {
		return errors.New("计划队列名无效")
	}
	seen := make(map[string]bool, len(plans))
	for _, plan := range plans {
		if plan.ID == "" || strings.TrimSpace(plan.ID) != plan.ID || seen[plan.ID] {
			return fmt.Errorf("计划 ID 无效或重复 %q", plan.ID)
		}
		seen[plan.ID] = true
		if plan.Interval < 0 || plan.Interval%time.Second != 0 || plan.Cron != strings.TrimSpace(plan.Cron) || (plan.Interval == 0) == (plan.Cron == "") {
			return fmt.Errorf("计划 %s 须设置间隔或 Cron 其中一项", plan.ID)
		}
		if plan.Interval > 0 && plan.Interval < time.Minute || cronBelowMinute(plan.Cron) {
			return fmt.Errorf("计划 %s 的补扫间隔至少为 1 分钟", plan.ID)
		}
		if len(plan.Description) > 512 || len(plan.Cron) > 256 || len(plan.Args) > 16 {
			return fmt.Errorf("计划 %s 超过说明、表达式长度或参数数量限制", plan.ID)
		}
		if err := checkHandler(plan, source); err != nil {
			return fmt.Errorf("计划 %s: %w", plan.ID, err)
		}
	}
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return err
		}
		opt := scheduleOptions(queue, plan)
		if err := ensureServiceSchedule(ctx, sc, opt, source); err != nil {
			return fmt.Errorf("核对计划 %s: %w", opt.ID, err)
		}
	}
	return nil
}

// cronBelowMinute 检查 Temporal 的两种秒级写法。七字段的秒位只允许单一秒值，其他语法交由服务端校验。
func cronBelowMinute(expr string) bool {
	expr, _, _ = strings.Cut(expr, "#")
	fields := strings.Fields(expr)
	if len(fields) > 0 && (strings.HasPrefix(fields[0], "CRON_TZ=") || strings.HasPrefix(fields[0], "TZ=")) {
		fields = fields[1:]
	}
	if len(fields) == 2 && fields[0] == "@every" {
		interval, _, _ := strings.Cut(fields[1], "/")
		d, err := time.ParseDuration(interval)
		return err == nil && d < time.Minute
	}
	if len(fields) == 7 {
		_, err := strconv.Atoi(fields[0])
		return err != nil
	}
	return false
}

// checkHandler 检查工作流签名和固定参数。生成计划只允许标量；手写计划的结构体须由所属服务显式校验。
func checkHandler(plan ScheduleConfig, source scheduleSource) error {
	fn := reflect.ValueOf(plan.Workflow)
	if fn.Kind() != reflect.Func || fn.IsNil() {
		return errors.New("须绑定 Workflow 方法")
	}
	t := fn.Type()
	if t.IsVariadic() || t.NumIn() != len(plan.Args)+1 || t.In(0) != reflect.TypeFor[wf.Context]() ||
		t.NumOut() < 1 || t.NumOut() > 2 || t.Out(t.NumOut()-1) != reflect.TypeFor[error]() {
		return errors.New("工作流签名或参数个数不匹配")
	}
	for i, arg := range plan.Args {
		switch v := arg.(type) {
		case string:
			if len(v) > 256 {
				return fmt.Errorf("固定参数 %d 超过 256 字节", i)
			}
		case bool, int:
		case interface{ IsFixedScheduleArgument() bool }:
			// 固定值不携带每次执行才产生的租户、游标或待处理队列，也不在错误中打印输入。
			if source != startupPlans || reflect.TypeOf(v).Kind() != reflect.Struct || !v.IsFixedScheduleArgument() {
				return fmt.Errorf("固定参数 %d 不是允许的计划初始值", i)
			}
		default:
			return fmt.Errorf("固定参数 %d 须为字符串、布尔或整数", i)
		}
		if reflect.TypeOf(arg) != t.In(i+1) {
			return fmt.Errorf("固定参数 %d 类型不匹配", i)
		}
	}
	return nil
}

// ensureServiceSchedule 仅在服务端确认计划缺失时创建，已存在和并发创建的计划都须通过同一回读检查。
func ensureServiceSchedule(ctx context.Context, sc client.ScheduleClient, opt client.ScheduleOptions, source scheduleSource) error {
	handle := sc.GetHandle(ctx, opt.ID)
	desc, err := handle.Describe(ctx)
	var missing *serviceerror.NotFound
	if errors.As(err, &missing) {
		_, createErr := sc.Create(ctx, opt)
		// 多副本同时创建或响应中断时只能回读原 ID，不能换名重试或覆盖已有计划。
		var exists *serviceerror.AlreadyExists
		// 手写计划由服务自己处理依赖降级。只有服务级计划允许通过成功回读消解不确定的创建结果。
		if createErr != nil && !errors.Is(createErr, temporal.ErrScheduleAlreadyRunning) && !errors.As(createErr, &exists) &&
			(source != servicePlans || !uncertainCreate(createErr)) {
			return createErr
		}
		desc, err = handle.Describe(ctx)
		if err != nil {
			return errors.Join(createErr, err)
		}
	} else if err != nil {
		return err
	}
	return verifyServiceSchedule(desc, opt)
}

func uncertainCreate(err error) bool {
	var unavailable *serviceerror.Unavailable
	var timeout *serviceerror.DeadlineExceeded
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) || errors.As(err, &unavailable) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// 只比较服务拥有的固定信息，保留操作员在 Temporal 的暂停、调频等操作。
// Describe 的参数是编码后的 Payload，不能用普通 Go 值直接比较。
func verifyServiceSchedule(desc *client.ScheduleDescription, opt client.ScheduleOptions) error {
	if desc == nil {
		return errors.New("未返回计划详情")
	}
	dc := converter.GetDefaultDataConverter()
	for _, key := range []string{MemoKeyManagedBy, MemoKeyService, MemoKeyType} {
		value := desc.Memo.GetFields()[key]
		var owner string
		if value == nil || dc.FromPayload(value, &owner) != nil || owner != opt.Memo[key] {
			return errors.New("计划归属冲突")
		}
	}
	want := opt.Action.(*client.ScheduleWorkflowAction)
	full := runtime.FuncForPC(reflect.ValueOf(want.Workflow).Pointer()).Name()
	name := strings.TrimSuffix(full[strings.LastIndexByte(full, '.')+1:], "-fm")
	action, ok := desc.Schedule.Action.(*client.ScheduleWorkflowAction)
	if !ok || action == nil || action.TaskQueue != want.TaskQueue || action.Workflow != name {
		return errors.New("计划 Workflow 类型或队列冲突")
	}
	if len(want.Args) != len(action.Args) {
		return errors.New("计划参数数量冲突")
	}
	for i, arg := range want.Args {
		expected, err := dc.ToPayload(arg)
		actual, ok := action.Args[i].(*commonpb.Payload)
		if err != nil || !ok || !proto.Equal(actual, expected) {
			return fmt.Errorf("计划固定参数 %d 冲突", i)
		}
	}
	return nil
}
