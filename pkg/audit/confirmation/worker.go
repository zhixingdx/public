// Package confirmation 为普通审计事件和归档确认注册独立的 Temporal 补投计划。
package confirmation

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/app"
	"github.com/zhixingdx/public/pkg/audit"
	"github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/workflow"
	"github.com/zhixingdx/public/pkg/workflow/polling"
	"go.temporal.io/sdk/worker"
	wf "go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/proto"
)

const (
	addressEnv   = "PIVOT_AUDIT_TEMPORAL_ADDRESS"
	namespaceEnv = "PIVOT_AUDIT_TEMPORAL_NAMESPACE"
)

// Source 由启用审计的生成代码提供，Worker 不能接受工作流参数来选择源库。
type Source struct {
	Service string
	Runtime *audit.Runtime
	// PlatformIAM 区分共用服务名和原审计部署标识、但使用不同数据库的两个 IAM 实例。
	PlatformIAM bool
	// Ordinary 与 Archive 由生成器依据当前服务表注解确定，禁止读取未启用的表。
	Ordinary, Archive bool
}

func (s Source) queue(c *config.Config) string {
	prefix := s.Service
	if s.PlatformIAM {
		prefix += "-platform"
	}
	sum := sha256.Sum256([]byte(audit.DeploymentSource(c, s.Service)))
	return fmt.Sprintf("%s-audit-%x", prefix, sum[:8])
}

// 独立连接不向业务配置注入 workflow，避免启动原本禁用的租户 Worker。
func connection(c *config.Config) (*config.Config, error) {
	host, explicit := os.LookupEnv(addressEnv)
	ns, namespaceSet := os.LookupEnv(namespaceEnv)
	host, ns = strings.TrimSpace(host), strings.TrimSpace(ns)
	if explicit && host == "" || namespaceSet && ns == "" {
		return nil, errors.New("审计补投的 Temporal 地址和命名空间不能显式置空")
	}
	w := &config.Workflow{}
	if c.GetWorkflow() != nil {
		w = proto.Clone(c.GetWorkflow()).(*config.Workflow)
	}
	if explicit {
		w.HostPort = host
	}
	if namespaceSet {
		w.Namespace = ns
	}
	if strings.TrimSpace(w.HostPort) == "" {
		if namespaceSet {
			return nil, errors.New("审计补投的 Temporal 命名空间缺少连接地址")
		}
		return nil, nil
	}
	return &config.Config{Workflow: w}, nil
}

// NewApp 沿用平台宿主及 Wire 逆序回收。独立队列的计划核对失败时阻止启动。
func NewApp(logger log.Logger, c *config.Config, servers []transport.Server, source Source) (*kratos.App, func(), error) {
	deployment := audit.DeploymentSource(c, source.Service)
	if source.Service == "" || (!source.Archive && !source.Ordinary) || (source.PlatformIAM && source.Service != "base-iam") ||
		(source.Archive && !source.Runtime.ConfirmationOutboxBound(source.Service, deployment)) ||
		(source.Ordinary && !source.Runtime.OutboxBound(source.Service, deployment)) {
		return nil, nil, errors.New("审计补投未绑定当前源库或部署域不符")
	}
	conn, err := connection(c)
	if err != nil {
		return nil, nil, err
	}
	if conn == nil && source.Ordinary {
		return nil, nil, errors.New("启用普通审计必须配置 Temporal 补投地址 workflow.hostPort 或 " + addressEnv)
	}
	cleanup := func() {}
	if conn != nil {
		client, closeClient, err := workflow.NewLazyTemporalClient(conn, logger)
		if err != nil {
			return nil, nil, err
		}
		cleanup = closeClient
		// 限制专用队列的空闲轮询与活动槽。单次补投在 Activity 内有界并发。
		opts := worker.Options{
			MaxConcurrentWorkflowTaskPollers: 2, MaxConcurrentActivityTaskPollers: 1,
			MaxConcurrentWorkflowTaskExecutionSize: 2, MaxConcurrentActivityExecutionSize: 1,
			WorkerStopTimeout: 5 * time.Second,
		}
		srv := workflow.NewWorkerServer(client, source.queue(c), opts, nil, workflow.WithServiceSchedules(source))
		servers = append(servers, srv)
	} else if logger != nil {
		log.NewHelper(logger).Warn("当前副本未配置 Temporal，只做提交后即时投递，须由同一源库的其他副本承担补投")
	}
	instance, err := app.NewServerApp(logger, c, servers...)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return instance, cleanup, nil
}

// AutoSchedules 普通事件与归档确认独立补投，互不占用对方的批次配额。
func (s Source) AutoSchedules() []workflow.ScheduleConfig {
	var plans []workflow.ScheduleConfig
	if s.Archive {
		plans = append(plans, workflow.ScheduleConfig{ID: "confirmations", Description: "核实本源库已提交的删除与恢复确认", Interval: time.Minute, Workflow: s.AuditConfirmationsWorkflow})
	}
	if s.Ordinary {
		plans = append(plans, workflow.ScheduleConfig{ID: "outbox", Description: "补投已提交的普通审计事件", Interval: time.Minute, Workflow: s.AuditOutboxWorkflow})
	}
	return plans
}

// RegisterScheduled 仅注册当前部署已绑定的源表。
func (s Source) RegisterScheduled(w worker.Worker) {
	if s.Archive {
		w.RegisterWorkflow(s.AuditConfirmationsWorkflow)
		w.RegisterActivity(s.AuditConfirmationsActivity)
	}
	if s.Ordinary {
		w.RegisterWorkflow(s.AuditOutboxWorkflow)
		w.RegisterActivity(s.AuditOutboxActivity)
	}
}

// AuditOutboxWorkflow 不携带业务参数，明细只存放在源库内。
func (s Source) AuditOutboxWorkflow(ctx wf.Context) error {
	return polling.Execute(ctx, s.AuditOutboxActivity)
}

// AuditOutboxActivity 以源库租约协调即时投递和多个副本的补投。
func (s Source) AuditOutboxActivity(ctx context.Context) error { return s.Runtime.DeliverOutbox(ctx) }

// AuditConfirmationsWorkflow 由计划驱动源库的归档确认检查。
func (s Source) AuditConfirmationsWorkflow(ctx wf.Context) error {
	return polling.Execute(ctx, s.AuditConfirmationsActivity)
}

// AuditConfirmationsActivity 按租户限流清理已确认的归档待办。
func (s Source) AuditConfirmationsActivity(ctx context.Context) error {
	return polling.RunActivity(ctx, polling.Options{
		BatchSize: 40, Concurrency: 4, PerTenant: 2, ItemTimeout: 2 * time.Second,
	}, s.Runtime.ConfirmationSource)
}
