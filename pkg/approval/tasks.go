package approval

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhixingdx/public/api/config/v1"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	runtime "github.com/zhixingdx/public/pkg/workflow"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/workflow"
)

// Tasks 在 Wire 构造期绑定来源仓储和本服务 Worker。
type Tasks struct {
	Jobs []Work
	pump *Pump
}

func (t *Tasks) Bind(cl client.Client, queue string) *Pump {
	if t == nil || len(t.Jobs) == 0 {
		return nil
	}
	t.pump = NewPump(cl, queue, t.Jobs...)
	return t.pump
}

// Notify 只在本地事务结束后使用。丢信号由分钟计划恢复，不改变已提交的业务结果。
func (t *Tasks) Notify(ctx context.Context) {
	if t != nil && t.pump != nil {
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := t.pump.Wake(call); err != nil {
			log.Warn("审批核对唤醒失败，等待本服务计划恢复")
		}
	}
}

func (t *Tasks) Maintain(ctx workflow.Context) error {
	if t == nil || t.pump == nil {
		return nil
	}
	return t.pump.Maintain(ctx)
}

// Dial 核实本服务具备执行工作流和批处理的能力后才接收新申请。
func Dial(c *config.Config, queue string, logger log.Logger) (client.Client, func(), error) {
	if strings.TrimSpace(c.GetWorkflow().GetHostPort()) == "" || strings.TrimSpace(c.GetWorkflow().GetNamespace()) == "" {
		return nil, nil, errors.New("来源审批需要明确 workflow.hostPort 和 workflow.namespace")
	}
	opts := runtime.GetTemporalWorkerOptions(queue, c)
	if opts.DisableWorkflowWorker || opts.LocalActivityWorkerOnly {
		return nil, nil, errors.New("来源审批需要同时启用 Workflow 和 Activity")
	}
	return runtime.DialTemporalClient(context.Background(), c, logger)
}
