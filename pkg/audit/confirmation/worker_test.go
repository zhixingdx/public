package confirmation

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/audit"
	"go.temporal.io/sdk/worker"
	wf "go.temporal.io/sdk/workflow"
)

func TestQueueBoundToSource(t *testing.T) {
	c := &config.Config{Server: &config.Server{Name: "base-iam", Env: "prod"}}
	source := Source{Service: "base-iam"}
	id := source.queue(c)
	require.Regexp(t, "^base-iam-audit-[0-9a-f]{16}$", id)
	c.Server.Id = "another-pod"
	require.Equal(t, id, source.queue(c))
	source.PlatformIAM = true
	require.NotEqual(t, id, source.queue(c))
	source.PlatformIAM = false
	c.Server.Env = "staging"
	require.NotEqual(t, id, source.queue(c))
	c.Server.Env, c.Server.Name = "prod", "other"
	require.NotEqual(t, id, source.queue(c))
	require.NotEqual(t, id, Source{Service: "base-user"}.queue(c))
}

func TestAuditConnectionDoesNotEnableBusinessWorker(t *testing.T) {
	for _, key := range []string{addressEnv, namespaceEnv} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	api := &config.Config{}
	conn, err := connection(api)
	require.NoError(t, err)
	require.Nil(t, conn)
	business := &config.Config{Workflow: &config.Workflow{HostPort: "business:7233", Namespace: "ordinary"}}
	conn, err = connection(business)
	require.NoError(t, err)
	require.Equal(t, "business:7233", conn.Workflow.HostPort)
	require.Equal(t, "ordinary", conn.Workflow.Namespace)
	t.Setenv(namespaceEnv, "audit")
	_, err = connection(api)
	require.Error(t, err)
	t.Setenv(addressEnv, "temporal:7233")
	for _, cfg := range []*config.Config{api, business} {
		conn, err = connection(cfg)
		require.NoError(t, err)
		require.Equal(t, "temporal:7233", conn.Workflow.HostPort)
		require.Equal(t, "audit", conn.Workflow.Namespace)
	}
	require.Nil(t, api.Workflow)
	require.Equal(t, "business:7233", business.Workflow.HostPort)
	require.Equal(t, "ordinary", business.Workflow.Namespace)
	t.Setenv(addressEnv, " ")
	_, err = connection(business)
	require.Error(t, err)
}

type registration struct {
	worker.Worker
	workflows, activities []any
}

func (r *registration) RegisterActivity(v any) { r.activities = append(r.activities, v) }
func (r *registration) RegisterWorkflow(v any) { r.workflows = append(r.workflows, v) }

func TestOneScheduleWithoutPayload(t *testing.T) {
	source := Source{Service: "base-user"}
	plans := source.AutoSchedules()
	require.Len(t, plans, 1)
	require.Equal(t, "confirmations", plans[0].ID)
	require.Empty(t, plans[0].Args)
	require.Equal(t, time.Minute, plans[0].Interval)
	reg := &registration{}
	source.RegisterScheduled(reg)
	require.Len(t, reg.workflows, 1)
	require.Len(t, reg.activities, 1)
	require.IsType(t, (func(wf.Context) error)(nil), reg.workflows[0])
	require.IsType(t, (func(context.Context) error)(nil), reg.activities[0])
	// 启动时若 Wire 漏装配源库，即使连接未配置也不能悄悄降级。
	for _, r := range []*audit.Runtime{nil, {}} {
		_, _, err := NewApp(nil, &config.Config{}, nil, Source{Service: "base-user", Runtime: r})
		require.ErrorContains(t, err, "未绑定")
	}
}
