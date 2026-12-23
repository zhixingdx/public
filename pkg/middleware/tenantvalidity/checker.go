package tenantvalidity

import (
	"context"
	"strings"
	"time"

	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// Checker 用于只能在 HTTP 业务方法内核实归属的终端。浏览器凭证和请求头不参与终端授权。
type Checker struct {
	g *gate
}

func NewChecker(c *config.Config, common *lang.CommonLang) (*Checker, func(), error) {
	if c.GetTenantValidity().GetDisabled() {
		return nil, func() {}, nil
	}
	g, cleanup, err := newGate(c, "device", common)
	if err != nil {
		return nil, nil, err
	}
	return &Checker{g: g}, cleanup, nil
}

// CheckResolved 必须在验证终端会话与设备归属后调用。resolve 只使用参数中的新上下文及已验证的单位。
// 不存在或被停用的单位返回空渠道与 nil，目录错误则返回非 nil 错误。
func (c *Checker) CheckResolved(ctx context.Context, tenantID string, resolve func(context.Context) (string, error)) error {
	if c == nil {
		return nil
	}
	if c.g.observe {
		if c.g.samples.Allow() {
			go func() {
				if reason := c.check(context.Background(), tenantID, resolve); reason != "" {
					c.g.recordObservation(reason)
				}
			}()
		} else {
			c.g.metrics.count("sampled_out")
		}
		return nil
	}
	if reason := c.check(ctx, tenantID, resolve); reason != "" {
		c.g.metrics.count("rejected")
		return c.g.failure(ctx, reason)
	}
	return nil
}

func (c *Checker) check(ctx context.Context, id string, resolve func(context.Context) (string, error)) string {
	if !meta.ValidTenantID(id) || !validUnit(id) {
		return "TENANT_CONTEXT_INVALID"
	}
	if ctx.Err() != nil || resolve == nil {
		return unavailable
	}
	call, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()
	realm, err := resolve(call)
	if err != nil || call.Err() != nil || ctx.Err() != nil {
		return unavailable
	}
	if normalized, err := meta.NormalizeRealm(realm); err != nil || strings.TrimSpace(realm) == "" || normalized != realm {
		return "SUBSCRIPTION_DENIED"
	}
	_, reason := c.g.refresh(ctx, scope{realm, id})
	return reason
}
