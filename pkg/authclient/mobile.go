package authclient

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-kratos/kratos/v3/transport"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/utils"
)

// MobileGateway 只允许专属网关实例直接连接目录。成员入口由部署固定单位。
type MobileGateway struct {
	Peer     string `json:"peer"`
	Origin   string `json:"origin"`
	Realm    string `json:"realm"`
	TenantID string `json:"tenantId,omitempty"`
}

const (
	mobileMarker   = "X-Pivot-Mobile"
	mobileHandle   = "X-Pivot-Refresh"
	mobileDeadline = "X-Pivot-Session-Expires"
)

// valid 在启动时排除平台目录、非 HTTPS 站点、模糊的网关名和错绑单位。
func (m MobileGateway) valid(scope CookieScope) bool {
	u, err := url.Parse(m.Origin)
	realm, realmErr := meta.NormalizeRealm(m.Realm)
	if err != nil || u.Scheme != "https" || len(m.Origin) > 512 || u.Hostname() == "" || m.Origin != "https://"+u.Host ||
		!utils.ValidProxyName(m.Peer) || realmErr != nil || m.Realm != realm {
		return false
	}
	switch scope.Domain {
	case identity.Passport:
		return scope.Namespace == "base-user" && m.TenantID == ""
	case identity.Staff:
		return scope.Namespace == "base-iam" && m.TenantID == ""
	case identity.Member:
		return scope.Namespace == "shared-member" && meta.ValidTenantID(m.TenantID)
	}
	return false
}

type mobileKey struct{}
type mobileRequest struct {
	scope                    CookieScope
	tenant, origin, platform string
	exchange                 bool
}

// mobileFromContext 只读最后一跳已验证的内部上下文，不读取可传播的身份提示。
func mobileFromContext(ctx context.Context) (mobileRequest, bool) {
	m, ok := ctx.Value(mobileKey{}).(mobileRequest)
	return m, ok
}

// single 要求恰有一个非空值，拒绝代理合并的歧义请求。
func single(h http.Header, name string) string {
	values := h.Values(name)
	if len(values) != 1 || strings.ContainsAny(values[0], ", \t\r\n") {
		return ""
	}
	return values[0]
}

// nativeRequest 拒绝混用浏览器凭据、跨站线索与原生句柄。普通请求不允许持有刷新材料。
func (m MobileGateway) nativeRequest(r *http.Request, scope CookieScope) (mobileRequest, bool) {
	h := r.Header
	platform := single(h, "X-Md-Global-Platform")
	if !m.valid(scope) || "https://"+r.Host != m.Origin || single(h, mobileMarker) != "v1" ||
		single(h, "X-Forwarded-Proto") != "https" || single(h, "X-Md-Global-Channel") != "app" ||
		single(h, "X-Md-Global-Realm") != m.Realm || (platform != "ios" && platform != "android") {
		return mobileRequest{}, false
	}
	for _, key := range []string{"Origin", "Referer", "Cookie", "X-Pivot-Site", "X-Pivot-Client-Origin", mobileDeadline} {
		if len(h.Values(key)) > 0 {
			return mobileRequest{}, false
		}
	}
	for key := range h {
		if strings.HasPrefix(strings.ToLower(key), "sec-fetch-") {
			return mobileRequest{}, false
		}
	}
	app, useType := "tenant", "client"
	tenant := single(h, meta.TenantIDHeader)
	exchange := false
	switch scope.Domain {
	case identity.Passport:
		if len(h.Values(meta.TenantIDHeader)) != 0 {
			return mobileRequest{}, false
		}
	case identity.Staff:
		useType = "tenant"
		// 通行证查询与换票尚无员工上下文。目标单位由 IAM 从换票请求验证。
		exchange = r.URL.Path == "/api/tenant/v1/base/iam/sessions:loginByUser"
		if exchange || r.URL.Path == "/api/tenant/v1/base/iam/me/staffBindings:resolve" {
			if r.Method != http.MethodPost || len(h.Values(meta.TenantIDHeader)) != 0 ||
				!strings.HasPrefix(h.Get("Authorization"), "Bearer ") {
				return mobileRequest{}, false
			}
		} else if !meta.ValidTenantID(tenant) {
			return mobileRequest{}, false
		}
	case identity.Member:
		app = "member"
		if tenant != m.TenantID {
			return mobileRequest{}, false
		}
	}
	if single(h, "X-Md-Global-App") != app || single(h, "X-Md-Global-Use-Type") != useType {
		return mobileRequest{}, false
	}
	if strings.HasSuffix(r.URL.Path, "/sessions:refresh") {
		handle := single(h, mobileHandle)
		if r.Method != http.MethodPost || single(h, "X-Pivot-Session") != "refresh" || len(h.Values("Authorization")) != 0 ||
			handle == "" || len(handle) > 1024 || single(h, "X-Md-Global-Client-Id") == "" {
			return mobileRequest{}, false
		}
	} else if len(h.Values(mobileHandle)) != 0 || len(h.Values("X-Pivot-Session")) != 0 {
		return mobileRequest{}, false
	}
	if !(utils.TrustedProxyHosts{m.Peer}).AcceptsPeer(r) {
		return mobileRequest{}, false
	}
	return mobileRequest{scope, tenant, m.Origin, platform, exchange}, true
}

// MobileFilter 只安装在各目录的门户入口。缺省不开放，带原生材料的请求不得退到浏览器逻辑。
func (c *DirectoryConfig) MobileFilter(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values(mobileMarker)) == 0 && len(r.Header.Values(mobileHandle)) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if c == nil || c.Mobile == nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		m, ok := c.Mobile.nativeRequest(r, c.Cookie())
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), mobileKey{}, m)))
	})
}

// deliver 把原生句柄和绝对截止交给专用传输适配器。不能向其他目录或失败响应降级发送 Cookie。
func (m mobileRequest) deliver(ctx context.Context, scope CookieScope, tenant string, t Tokens) error {
	tr, ok := transport.FromServerContext(ctx)
	if !ok || m.scope != scope || (!m.exchange && m.tenant != tenant) ||
		(m.exchange && !meta.ValidTenantID(tenant)) || tr.ReplyHeader().Get(mobileHandle) != "" {
		return ErrSessionStorage
	}
	tr.ReplyHeader().Set("Cache-Control", "no-store")
	tr.ReplyHeader().Set(mobileHandle, t.Handle)
	tr.ReplyHeader().Set(mobileDeadline, strconv.FormatInt(t.ExpiresAt, 10))
	return nil
}

// handleScope 隔离交付方式与站点，不改变已有 Web 的保护域和会话族定位。
func (v *SessionVault) handleScope(ctx context.Context, binding string) string {
	if m, ok := mobileFromContext(ctx); ok {
		return "native/v1/" + m.platform + "/" + m.origin + "/" + binding
	}
	return "handle/" + binding
}
