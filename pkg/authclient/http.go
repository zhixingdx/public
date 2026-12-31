package authclient

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	kh "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// securityOrigin 仅供展示能力判断。同源 GET 常省略 Origin，界面可补充仅含来源的提示。
// 无法确定时关闭入口。该提示不参与登录、站点选择或 WebAuthn 验证。
func securityOrigin(r *http.Request) string {
	if r == nil {
		return ""
	}
	raw := r.Header.Get("Origin")
	if raw == "" {
		raw = r.Header.Get("X-Pivot-Client-Origin")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || raw != "https://"+u.Host || len(raw) > 512 {
		return ""
	}
	return "https://" + strings.ToLower(u.Host)
}

// CookieScope 由部署固定，命名空间与网关选取的 Cookie 名一致。业务服务的证书名可独立变更。
type CookieScope struct {
	Domain    identity.Domain
	Namespace string
}

// Cookie 将目录身份转换为受限的浏览器会话范围。
func (c *DirectoryConfig) Cookie() CookieScope {
	if c == nil {
		return CookieScope{}
	}
	return CookieScope{Domain: c.Domain, Namespace: c.Namespace}
}

// valid 确认 Cookie 所属身份域和工作负载命名空间有效。
func (s CookieScope) valid() bool {
	return s.Domain.Valid() && meta.ValidWorkloadName(s.Namespace) && !strings.ContainsAny(s.Namespace, "0123456789")
}

var cookieTenant = regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`)

// 同一浏览器中不同目录、渠道与所属单位各用独立 Cookie。__Host- 禁止父域共享。
func sessionCookie(ctx context.Context, scope CookieScope, tenantID string) (*http.Cookie, error) {
	if !scope.valid() {
		return nil, ErrSessionStorage
	}
	switch scope.Domain {
	case identity.Passport:
		if tenantID != "" {
			return nil, ErrSessionExpired
		}
	case identity.Staff, identity.Member:
		if !cookieTenant.MatchString(tenantID) {
			return nil, ErrSessionExpired
		}
	}
	realm, err := meta.GetRealm(ctx)
	if err != nil {
		return nil, ErrSessionExpired
	}
	// 网关按当前路径和站点身份筛选唯一 Cookie。两个片段均不允许点号。
	name := "__Host-pivot-" + scope.Namespace + "." + realm + "." + tenantID
	return &http.Cookie{Name: name, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode}, nil
}

// SetSessionCookie 只设置刷新句柄，访问凭证及内部引用不得写入 Cookie。
func SetSessionCookie(ctx context.Context, scope CookieScope, tenantID string, t Tokens) error {
	cookie, err := sessionCookie(ctx, scope, tenantID)
	if err != nil {
		return err
	}
	if _, ok := kh.RequestFromServerContext(ctx); !ok {
		return ErrSessionStorage
	}
	seconds := t.ExpiresAt - time.Now().Unix()
	if seconds < 1 || seconds > 31*86400 || t.Handle == "" || len(t.Handle) > 1024 || t.Handle == t.Access {
		return ErrSessionExpired
	}
	cookie.Value = t.Handle
	cookie.MaxAge = int(seconds)
	cookie.Expires = time.Unix(t.ExpiresAt, 0).UTC()
	if cookie.Valid() != nil {
		return ErrSessionStorage
	}
	if m, ok := mobileFromContext(ctx); ok {
		return m.deliver(ctx, scope, tenantID, t)
	}
	kh.SetCookie(ctx, cookie)
	return nil
}

// ClearSessionCookie 按原始作用域使会话 Cookie 立即失效。
func ClearSessionCookie(ctx context.Context, scope CookieScope, tenantID string) {
	cookie, err := sessionCookie(ctx, scope, tenantID)
	if err != nil {
		return
	}
	if _, ok := mobileFromContext(ctx); ok {
		return
	}
	cookie.MaxAge = -1
	cookie.Expires = time.Unix(1, 0).UTC()
	kh.SetCookie(ctx, cookie)
}

// 外部站点入口必须覆盖转发的 X-Pivot-Site，禁止从原请求透传。直连 TLS 按当前 Host 核对。
func sameSiteRequest(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost || len(r.Header.Values("Origin")) != 1 ||
		len(r.Header.Values("X-Pivot-Session")) != 1 || r.Header.Get("X-Pivot-Session") != "refresh" ||
		len(r.Header.Values("Authorization")) != 0 {
		return false
	}
	if sites := r.Header.Values("Sec-Fetch-Site"); len(sites) > 1 || len(sites) == 1 && sites[0] != "same-origin" {
		return false
	}
	origin := r.Header.Get("Origin")
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || origin != "https://"+u.Host {
		return false
	}
	if r.TLS != nil {
		return strings.EqualFold(u.Host, r.Host)
	}
	return len(r.Header.Values("X-Pivot-Site")) == 1 && strings.EqualFold(origin, r.Header.Get("X-Pivot-Site"))
}

// RefreshHandle 拒绝跨站及重复 Cookie，再取出当前目录的刷新句柄。
func RefreshHandle(ctx context.Context, scope CookieScope, tenantID string) (string, error) {
	r, ok := kh.RequestFromServerContext(ctx)
	if !ok {
		return "", ErrSessionExpired
	}
	if m, isMobile := mobileFromContext(ctx); isMobile {
		if m.scope != scope || m.tenant != tenantID || !strings.HasSuffix(r.URL.Path, "/sessions:refresh") || single(r.Header, mobileHandle) == "" {
			return "", ErrSessionExpired
		}
		return single(r.Header, mobileHandle), nil
	}
	if !sameSiteRequest(r) {
		return "", ErrSessionExpired
	}
	spec, err := sessionCookie(ctx, scope, tenantID)
	if err != nil {
		return "", err
	}
	matches := r.CookiesNamed(spec.Name)
	if len(matches) != 1 || matches[0].Value == "" || len(matches[0].Value) > 1024 {
		return "", ErrSessionExpired
	}
	return matches[0].Value, nil
}
