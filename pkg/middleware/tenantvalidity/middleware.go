// Package tenantvalidity 在 HTTP 租户业务入口通过本地状态或独立凭证核验服务期限。
package tenantvalidity

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	kh "github.com/go-kratos/kratos/v3/transport/http"
	pb "github.com/zhixingdx/public/api/base/subscription/v1"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/tenanttoken"
	"golang.org/x/time/rate"
)

const Header = "X-Tenant-Validity"

type issuer func(context.Context, string) (*pb.IssueTenantValidityReply, error)
type gate struct {
	afterExpiry []string
	common      *lang.CommonLang
	project     string
	ttlSeconds  int64
	observe     bool
	samples     *rate.Limiter // 只控制观察模式的异步抽样，不影响正式请求。
	keys        *tenanttoken.Verifier
	issue       issuer
	calls       *issueGroup
	device      bool
	metrics     *gateMetrics
}
type scope struct{ realm, id string }
type result struct {
	claims tenanttoken.Claims
	token  string
}
type resultKey struct{}

func validUnit(id string) bool { return len(id) <= 15 && id != "0" && !strings.HasPrefix(id, "r:") }

// resourceScope 只使用业务中间件核实后的资源身份。通用 metadata 允许系统域和较长的角色标识，
// 订阅凭证只接受租户服务可登记的单位，渠道也必须无歧义。
func resourceScope(ctx context.Context) (scope, bool) {
	id, err := meta.GetTenantID(ctx)
	if err != nil || !validUnit(id) {
		return scope{}, false
	}
	md, _ := metadata.FromServerContext(ctx)
	if len(md.Values("x-md-global-realm")) > 1 {
		return scope{}, false
	}
	realm, realmErr := meta.GetRealm(ctx)
	return scope{realm, id}, realmErr == nil
}

// FromContext 返回本次期限检查的结果。本地模式只有核实时间、本地截止和修订，不含签名凭证。
// 请求自带有效票时第二个返回值为空。未接入、豁免和观察模式下第三个返回值为 false。
func FromContext(ctx context.Context) (tenanttoken.Claims, string, bool) {
	v, ok := ctx.Value(resultKey{}).(result)
	return v.claims, v.token, ok
}

func readToken(ctx context.Context, tr transport.Transporter, name string) (string, error) {
	if name == "" {
		h := tr.RequestHeader()
		values := h.Values(Header)
		if len(values) == 0 {
			return "", nil
		}
		if len(values) != 1 || values[0] == "" {
			return "", tenanttoken.ErrInvalid
		}
		return values[0], nil
	}
	req, ok := kh.RequestFromServerContext(ctx)
	if !ok {
		return "", tenanttoken.ErrInvalid
	}
	vals := req.CookiesNamed(name)
	if len(vals) == 0 {
		return "", nil
	}
	if len(vals) != 1 || vals[0].Value == "" {
		return "", tenanttoken.ErrInvalid
	}
	return vals[0].Value, nil
}

func writeToken(ctx context.Context, tr transport.Transporter, name, token string, maxAge int64) {
	tr.ReplyHeader().Set("Cache-Control", "private, no-store")
	if name == "" {
		if token != "" {
			tr.ReplyHeader().Set(Header, token)
		}
		return
	}
	kh.SetCookie(ctx, &http.Cookie{Name: name, Value: token, MaxAge: int(maxAge), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, Path: "/"})
}

func (g *gate) ttl() int64 {
	if g.ttlSeconds == 0 {
		return tenanttoken.Lifetime
	}
	return g.ttlSeconds
}

// 其他服务下发的同范围凭证可能期限更长。验签成功后按本入口的较短期限截断，到点重新核实。
func (g *gate) resolve(ctx context.Context, s scope, raw string) (result, string) {
	if g.keys == nil {
		return g.refresh(ctx, s)
	}
	if raw != "" {
		now := time.Now().Unix()
		c, err := g.keys.Verify(raw, g.project, s.realm, s.id, now)
		g.metrics.count("verified")
		if err == nil {
			c.ExpiresAt = min(c.ExpiresAt, c.IssuedAt+g.ttl())
			if now < c.ExpiresAt {
				return result{claims: c}, ""
			}
		} else if !errors.Is(err, tenanttoken.ErrExpired) {
			return result{}, "TENANT_TOKEN_INVALID"
		}
		g.metrics.count("expired")
	} else {
		g.metrics.count("missing")
	}
	return g.refresh(ctx, s)
}

func (g *gate) middleware(mode string, exemptOperations ...string) middleware.Middleware {
	// 只匹配当前监听器的完整操作名。与 IAM 的白名单和权限判断彼此独立。
	exempt := slices.Clone(exemptOperations)
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok || tr.Kind() != transport.KindHTTP {
				return nil, g.failure(ctx, unavailable)
			}
			op := tr.Operation()
			if strings.HasSuffix(op, "/Health") || slices.Contains(exempt, op) {
				return next(ctx, req)
			}
			var r result
			var reason, name string
			if s, valid := resourceScope(ctx); !valid {
				reason = "TENANT_CONTEXT_INVALID"
			} else {
				var raw string
				if g.keys != nil {
					if mode == "cookie" {
						name = g.keys.CookieName(g.project, s.realm, s.id)
					}
					var err error
					raw, err = readToken(ctx, tr, name)
					if err != nil {
						reason = "TENANT_TOKEN_INVALID"
					}
				}
				if reason == "" {
					r, reason = g.resolve(ctx, s, raw)
				}
			}
			if g.observe {
				if reason != "" {
					g.recordObservation(reason)
				}
				return next(ctx, req)
			}
			if reason != "" {
				if name != "" && reason != "SUBSCRIPTION_UNAVAILABLE" {
					writeToken(ctx, tr, name, "", -1)
				}
				// 原单收尾不签发有效期凭证，未开始、停用、终止、来源不可用等均不得借此放行。
				if reason == "SUBSCRIPTION_EXPIRED" && op != "" && slices.Contains(g.afterExpiry, op) {
					return next(ctx, req)
				}
				g.metrics.count("rejected")
				return nil, g.failure(ctx, reason)
			}
			// 验签、回源或调度等待可能跨过截止秒，进入业务前再核实一次。
			now := time.Now().Unix()
			if now < r.claims.IssuedAt || now >= r.claims.ExpiresAt {
				g.metrics.count("rejected")
				return nil, g.failure(ctx, unavailable)
			}
			if r.token != "" {
				ttl := r.claims.ExpiresAt - now
				writeToken(ctx, tr, name, r.token, ttl)
			}
			return next(context.WithValue(ctx, resultKey{}, r), req)
		}
	}
}

func (g *gate) failure(ctx context.Context, reason string) error {
	status := http.StatusForbidden
	switch reason {
	case "SUBSCRIPTION_UNAVAILABLE":
		status = http.StatusServiceUnavailable
	case "TENANT_CONTEXT_INVALID":
		status = http.StatusBadRequest
	}
	return kerrors.New(status, reason, g.common.GetTenantValidityMsg(ctx, reason))
}
