package preference

import (
	"context"
	"slices"
	"sync"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
)

type sessionKey struct{}

type accountSlot struct {
	mu       sync.Mutex
	tenantID string
	actorID  string
	bound    bool
}

// Session 在本地登录核验之前为指定完整 RPC 名安装一次性槽。仅本次请求可识别，
// 不修改公开身份协议，不把本地绑定放入跨服务元数据。
func Session(methods ...string) middleware.Middleware {
	operations := slices.Clone(methods)
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok || tr.Operation() == "" || !slices.Contains(operations, tr.Operation()) {
				return next(ctx, req)
			}
			// 本人响应和错误提示都不应进入浏览器或共享代理的 HTTP 缓存。
			tr.ReplyHeader().Set("Cache-Control", "private, no-store")
			slot := &accountSlot{}
			defer slot.clear()
			return next(context.WithValue(ctx, sessionKey{}, slot), req)
		}
	}
}

// clear 确保已结束的请求无法通过保留的上下文重新绑定或读取原账号。
func (s *accountSlot) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bound = true
	s.actorID, s.tenantID = "", ""
}

// BindAccount 仅在目录完成本地登录核验之后绑定本人账号。重复绑定不采信任一主体。
func BindAccount(ctx context.Context, tenantID, actorID string) {
	slot, _ := ctx.Value(sessionKey{}).(*accountSlot)
	if slot == nil {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.bound {
		slot.actorID, slot.tenantID = "", ""
		return
	}
	slot.bound = true
	slot.actorID, slot.tenantID = actorID, tenantID
}

// RequireAccount 在授权入口用当前已核验主体复核本次绑定，拒绝无绑定和跨主体复用。
func RequireAccount(ctx context.Context, tenantID, actorID string) error {
	slot, _ := ctx.Value(sessionKey{}).(*accountSlot)
	if slot == nil || actorID == "" {
		return ErrForbidden
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if !slot.bound || slot.tenantID != tenantID || slot.actorID != actorID {
		return ErrForbidden
	}
	return nil
}
