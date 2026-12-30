package workflow

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/zhixingdx/public/pkg/logger/kratoslog"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
)

// Memo key 常量
const (
	MemoKeyService     = "service"
	MemoKeyType        = "type"
	MemoKeyDescription = "description"
	MemoKeyInterval    = "interval"
	MemoKeyManagedBy   = "managed-by"

	MemoTypeScheduled      = "scheduled"
	MemoManagedByAutoSetup = "auto-setup"
)

// ScheduleConfig 定时任务配置
// 每个字段含义：
//   - ID: Schedule 标识，最终 Schedule ID 为 "{serviceName}-{ID}"
//   - Description: 任务描述，写入 Memo 供 Temporal UI 展示
//   - Workflow: Temporal Workflow 函数引用
//   - Interval: 固定执行间隔（与 Cron 二选一）
//   - Cron: Cron 表达式（与 Interval 二选一）
//   - Args: 固定字符串、布尔或整数。手写启动计划还可传显式实现 IsFixedScheduleArgument() bool 的结构体值。
type ScheduleConfig struct {
	ID          string
	Description string
	Workflow    any
	Interval    time.Duration
	Cron        string
	Args        []interface{}
}

// EnsureSchedules 在有限时间内核对计划并记录失败。启动钩子应使用可返回错误的 EnsureSchedulesContext。
func EnsureSchedules(temporalClient client.Client, serviceName string, schedules []ScheduleConfig, logger *log.Helper) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := EnsureSchedulesContext(ctx, temporalClient, serviceName, schedules, logger); err != nil {
		if logger == nil {
			logger = log.NewHelper(log.DefaultLogger)
		}
		logger.Errorw("msg", "核对定时任务失败", "service", serviceName, "err", err)
	}
}

// EnsureSchedulesContext 检查手写启动计划。只创建缺失项，归属、队列、工作流或定参冲突时交由调用方处理。
func EnsureSchedulesContext(ctx context.Context, temporalClient client.Client, serviceName string, schedules []ScheduleConfig, logger *log.Helper) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensureSchedules(ctx, temporalClient.ScheduleClient(), serviceName, schedules, startupPlans); err != nil {
		return err
	}
	if logger != nil {
		logger.Infow("msg", "定时任务核对完成", "service", serviceName, "count", len(schedules))
	}
	return nil
}

// scheduleOptions 为启动计划和服务级计划组装统一的 ID、执行动作和归属信息。
func scheduleOptions(serviceName string, s ScheduleConfig) client.ScheduleOptions {
	scheduleID := fmt.Sprintf("%s-%s", serviceName, s.ID)
	spec := client.ScheduleSpec{}
	intervalStr := ""
	if s.Cron != "" {
		spec.CronExpressions = []string{s.Cron}
		intervalStr = s.Cron
	} else {
		interval := client.ScheduleIntervalSpec{Every: s.Interval}
		if os.Getenv("PIVOT_LOCAL_SCHEDULES") == "1" {
			interval.Every, interval.Offset = localScheduleInterval(serviceName, s.ID, s.Interval)
		}
		spec.Intervals = []client.ScheduleIntervalSpec{interval}
		intervalStr = interval.Every.String()
	}

	action := &client.ScheduleWorkflowAction{
		Workflow:  s.Workflow,
		TaskQueue: serviceName,
	}
	if len(s.Args) > 0 {
		action.Args = s.Args
	}

	return client.ScheduleOptions{
		ID:      scheduleID,
		Spec:    spec,
		Action:  action,
		Overlap: enumspb.SCHEDULE_OVERLAP_POLICY_SKIP,
		Memo: map[string]any{
			MemoKeyService:     serviceName,
			MemoKeyType:        MemoTypeScheduled,
			MemoKeyDescription: s.Description,
			MemoKeyInterval:    intervalStr,
			MemoKeyManagedBy:   MemoManagedByAutoSetup,
		},
	}
}
