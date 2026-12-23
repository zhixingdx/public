package tenantvalidity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	kratosmeta "github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/middleware/metadata"
	kh "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/stretchr/testify/require"
	pb "github.com/zhixingdx/public/api/base/subscription/v1"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/tenanttoken"
	"golang.org/x/time/rate"
	"google.golang.org/protobuf/proto"
)

func keyPair(t testing.TB) (*tenanttoken.Signer, *tenanttoken.Verifier) {
	t.Helper()
	pub, pri, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	var sk [32]byte
	_, err = rand.Read(sk[:])
	require.NoError(t, err)
	scope := string(pem.EncodeToMemory(&pem.Block{Type: "OIPIVOT TENANT SCOPE KEY", Bytes: sk[:]}))
	key, err := x509.MarshalPKCS8PrivateKey(pri)
	require.NoError(t, err)
	signer, err := tenanttoken.LoadSigner(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})) + scope)
	require.NoError(t, err)
	key, err = x509.MarshalPKIXPublicKey(pub)
	require.NoError(t, err)
	verifier, err := tenanttoken.LoadVerifier(string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: key})) + scope)
	require.NoError(t, err)
	return signer, verifier
}

func TestExpirationAndScope(t *testing.T) {
	s, v := keyPair(t)
	for _, tt := range []struct{ end, want int64 }{{0, 1600}, {1100, 1100}, {4800, 1600}} {
		raw, err := s.Sign("demo", "default", "unit", 1000, tt.end, 55, 0)
		require.NoError(t, err)
		c, err := v.Verify(raw, "demo", "default", "unit", tt.want-1)
		require.NoError(t, err)
		require.Equal(t, uint64(55), c.Revision)
		require.Equal(t, tt.want, c.ExpiresAt)
		_, err = v.Verify(raw, "demo", "default", "unit", tt.want)
		require.ErrorIs(t, err, tenanttoken.ErrExpired)
		for _, args := range [][3]string{{"test", "default", "unit"}, {"demo", "demo", "unit"}, {"demo", "default", "unit2"}} {
			_, err = v.Verify(raw, args[0], args[1], args[2], tt.want)
			require.ErrorIs(t, err, tenanttoken.ErrInvalid)
		}
	}
	_, err := s.Sign("demo", "default", "unit", 1000, 1000, 55, 0)
	require.ErrorIs(t, err, tenanttoken.ErrExpired)
}

func handler(g *gate, mode string, exempt ...string) *kh.Server {
	if g.common == nil {
		g.common = lang.NewCommonLang(nil, nil)
	}
	srv := kh.NewServer(kh.Middleware(metadata.Server()))
	srv.Route("/").GET("/test", func(c kh.Context) error {
		kh.SetOperation(c, pb.OperationBaseSubscriptionPortalPlusCurrentTerm)
		_, err := c.Middleware(func(ctx context.Context, req any) (any, error) {
			if _, _, ok := FromContext(ctx); ok {
				c.Response().Header().Set("Checked", "true")
			}
			return nil, nil
		})(c, nil)
		return err
	})
	srv.Use("/*", g.middleware(mode, exempt...))
	return srv
}

func request(srv *kh.Server, id, token string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "https://localhost/test", nil)
	if id != "" {
		req.Header.Set("x-md-global-tenantid", id)
	}
	if token != "" {
		req.Header.Set(Header, token)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	return w
}

func TestHTTPValidity(t *testing.T) {
	s, v := keyPair(t)
	var issued int
	now := time.Now().Unix()
	state := "ACTIVE"
	g := &gate{project: "demo", keys: v, calls: newIssueGroup(), issue: func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
		issued++
		id, err := meta.GetTenantID(ctx)
		if err != nil {
			return nil, err
		}
		if state == "FAIL" {
			return nil, context.DeadlineExceeded
		}
		if state != "ACTIVE" {
			return &pb.IssueTenantValidityReply{State: state, Project: "demo", Realm: realm, TenantID: id, CheckedAt: now}, nil
		}
		raw, err := s.Sign("demo", realm, id, now, now+600, 1, 0)
		return &pb.IssueTenantValidityReply{State: state, Token: raw, EndExclusive: now + 600, Project: "demo", Realm: realm, TenantID: id, CheckedAt: now, Revision: 1}, err
	}}
	srv := handler(g, "")
	require.Equal(t, 400, request(srv, "", "", nil).Code)
	w := request(srv, "one", "", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	token := w.Header().Get(Header)
	require.NotEmpty(t, token)
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	require.Empty(t, w.Result().Cookies())
	require.Equal(t, "true", w.Header().Get("Checked"))
	w = request(srv, "one", token, nil)
	require.Equal(t, 200, w.Code)
	require.Empty(t, w.Header().Get(Header))
	require.Equal(t, 403, request(srv, "two", token, nil).Code)
	w = request(srv, "one", "invalid", nil)
	require.Equal(t, 403, w.Code)
	require.Contains(t, w.Body.String(), "TENANT_TOKEN_INVALID")
	require.Contains(t, w.Body.String(), "单位服务凭证无效，请刷新后重试")
	require.Equal(t, 1, issued)
	old, err := s.Sign("demo", "default", "one", now-60, now-5, 0, 0)
	require.NoError(t, err)
	require.NotEmpty(t, request(srv, "one", old, nil).Header().Get(Header))
	require.Equal(t, 2, issued)
	cookies := handler(g, "cookie")
	w = request(cookies, "one", token, nil)
	require.Empty(t, w.Header().Get(Header))
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	require.Len(t, w.Result().Cookies(), 1)
	c := w.Result().Cookies()[0]
	require.True(t, c.HttpOnly && c.Secure && c.Domain == "" && c.Path == "/" && c.MaxAge <= 600 && c.MaxAge > 0)
	require.Empty(t, request(cookies, "one", "", c).Result().Cookies())
	require.NotEqual(t, c.Name, request(cookies, "two", "", c).Result().Cookies()[0].Name)
	require.Equal(t, 4, issued)
	for status, message := range map[string]string{
		"EXPIRED":     "单位服务已到期，请联系管理员",
		"NOT_STARTED": "单位服务尚未生效",
		"REQUIRED":    "单位尚未开通服务，请联系管理员",
		"TERMINATED":  "单位服务已终止，请联系管理员",
		"DENIED":      "当前单位不可用，请联系管理员",
	} {
		state = status
		w = request(srv, status, "", nil)
		require.Equal(t, 403, w.Code)
		require.Contains(t, w.Body.String(), "SUBSCRIPTION_"+status)
		require.Contains(t, w.Body.String(), message)
		require.Empty(t, w.Header().Get("Checked"))
	}
	state = "FAIL"
	w = request(srv, "down", "", nil)
	require.Equal(t, 503, w.Code)
	require.Contains(t, w.Body.String(), "SUBSCRIPTION_UNAVAILABLE")
	require.Contains(t, w.Body.String(), "暂时无法确认服务状态，请稍后重试")
	// 完整操作名由当前服务绑定。其他服务、方法名后缀和通配字符串都不能匹配。
	opt := ""
	require.Equal(t, 200, request(handler(g, opt, pb.OperationBaseSubscriptionPortalPlusCurrentTerm), "", "", nil).Code)
	for _, op := range []string{"/*", "CurrentTerm", pb.OperationBaseSubscriptionManagePlusApplyTerm} {
		require.Equal(t, 400, request(handler(g, opt, op), "", "", nil).Code)
	}
}

// 签发请求不能继承 HTTP 调用方的身份。即使响应来自受信服务也核验租户及实际截止时间。
func TestIssuanceBoundary(t *testing.T) {
	s, v := keyPair(t)
	now := time.Now().Unix()
	token, err := s.Sign("demo", "edu", "one", now, now+120, 5, 0)
	require.NoError(t, err)
	for _, tc := range []struct {
		id   string
		end  int64
		want int
	}{{"one", now + 120, 200}, {"two", now + 120, 503}, {"one", now + 119, 503}} {
		var sent kratosmeta.Metadata
		g := &gate{project: "demo", keys: v, calls: newIssueGroup(), issue: func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
			sent, _ = kratosmeta.FromServerContext(ctx)
			return &pb.IssueTenantValidityReply{State: "ACTIVE", Token: token, EndExclusive: tc.end, Project: "demo", Realm: realm, TenantID: tc.id, CheckedAt: now, Revision: 5}, nil
		}}
		req := httptest.NewRequest("GET", "https://localhost/test", nil)
		req.Header.Set(meta.TenantIDHeader, tc.id)
		req.Header.Set("X-Md-Global-Realm", "edu")
		req.Header.Set(meta.ServiceIDHeader, "untrusted")
		req.Header.Set(meta.MemberIDHeader, "browser-user")
		w := httptest.NewRecorder()
		handler(g, "").ServeHTTP(w, req)
		require.Equal(t, tc.want, w.Code)
		require.Equal(t, kratosmeta.Metadata{meta.TenantIDHeader: {tc.id}, "x-md-global-realm": {"edu"}}, sent)
		if tc.want == 200 {
			require.Equal(t, token, w.Header().Get(Header))
		} else {
			require.Empty(t, w.Header().Get(Header))
			require.Empty(t, w.Header().Get("Checked"))
		}
	}
}

// 无效资源租户和多值渠道不属于可签发域，不能占用回源预算，也不能按第一条渠道放行。
func TestRejectInvalidResourceScopeBeforeIssuance(t *testing.T) {
	s, v := keyPair(t)
	var issued atomic.Int32
	g := &gate{project: "demo", keys: v, calls: newIssueGroup(), issue: func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
		issued.Add(1)
		return nil, context.DeadlineExceeded
	}}
	srv := handler(g, "")
	for _, id := range []string{"0", "r:operator", "1234567890123456"} {
		t.Run(id, func(t *testing.T) {
			w := request(srv, id, "", nil)
			require.Equal(t, 400, w.Code)
			require.Contains(t, w.Body.String(), "TENANT_CONTEXT_INVALID")
		})
	}
	const unit = "123456789012345"
	raw, err := s.Sign("demo", "default", unit, time.Now().Unix(), 0, 1, 0)
	require.NoError(t, err)
	require.Equal(t, 200, request(srv, unit, raw, nil).Code)
	req := httptest.NewRequest("GET", "https://localhost/test", nil)
	req.Header.Set(meta.TenantIDHeader, unit)
	req.Header.Add("X-Md-Global-Realm", "default")
	req.Header.Add("X-Md-Global-Realm", "edu")
	req.Header.Set(Header, raw)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	require.Equal(t, 400, w.Code)
	require.Contains(t, w.Body.String(), "TENANT_CONTEXT_INVALID")
	require.Zero(t, issued.Load())
}

func TestCoalescedIssuance(t *testing.T) {
	s, v := keyPair(t)
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		gate := &gate{project: "demo", keys: v, calls: newIssueGroup(), issue: func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
			n.Add(1)
			time.Sleep(80 * time.Millisecond)
			raw, err := s.Sign("demo", "default", "one", time.Now().Unix(), 0, 0, 0)
			return &pb.IssueTenantValidityReply{Token: raw, State: "EXEMPT", Project: "demo", Realm: "default", TenantID: "one", CheckedAt: time.Now().Unix()}, err
		}}
		srv := handler(gate, "")
		var wg sync.WaitGroup
		for range 30 {
			wg.Go(func() {
				if w := request(srv, "one", "", nil); w.Code != 200 {
					t.Errorf("并发签发失败 %d", w.Code)
				}
			})
		}
		wg.Wait()
		require.Equal(t, int32(1), n.Load())
	})
}

func TestOptionalListeners(t *testing.T) {
	srv := kh.NewServer()
	require.ErrorContains(t, Attach(&config.Config{}, srv, nil, nil), "project")
	require.NoError(t, Attach(&config.Config{TenantValidity: &config.TenantValidity{Disabled: true}}, srv, nil, nil))
	cfg := &config.TenantValidity{Mode: "cookies"}
	c := &config.Config{TenantValidity: cfg}
	require.ErrorContains(t, Attach(c, srv, nil, nil), "mode")
	cfg.Mode = "header"
	require.ErrorContains(t, Attach(c, srv, nil, nil), "services.base-subscription")
	c.Services = map[string]string{"base-subscription": "localhost:10011"}
	c.Project = "demo"
	cfg.TtlSeconds = 601
	require.ErrorContains(t, Attach(c, srv, nil, nil), "ttlSeconds")
	cfg.TtlSeconds = 0
	require.ErrorContains(t, Attach(c, srv, nil, nil), "tenantValidity.key")
	for _, env := range []string{"prod", " Production ", "prod-base", "production-base", "prod-shared", "production-shared"} {
		c.Server = &config.Server{Env: env}
		require.ErrorContains(t, Attach(c, srv, nil, nil), "grpcClientTLS")
		_, _, err := NewChecker(c, nil)
		require.ErrorContains(t, err, "grpcClientTLS")
	}
}

func TestObservationSamplingDoesNotRestrictEnforcement(t *testing.T) {
	g := &gate{project: "demo", observe: true, samples: rate.NewLimiter(0, 0), calls: newIssueGroup(), issue: func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
		return localReply(scope{"default", "demo"}, time.Now().Unix()), nil
	}}
	srv := handler(g, "")
	w := request(srv, "demo", "", nil)
	require.Equal(t, 200, w.Code)
	require.Empty(t, w.Header().Get("Checked"))
	require.Empty(t, w.Header().Get(Header))
	g.observe = false
	w = request(srv, "demo", "", nil)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "true", w.Header().Get("Checked"))
}

// 无状态模式每次完整验签。任何额外的签发调用都会导致测试失败。
func BenchmarkStatelessValidity(b *testing.B) {
	s, v := keyPair(b)
	now := time.Now().Unix()
	token, err := s.Sign("demo", "default", "unit", now, now+3600, 1, 0)
	require.NoError(b, err)
	g := &gate{project: "demo", keys: v}
	b.ReportAllocs()
	for b.Loop() {
		if _, reason := g.resolve(b.Context(), scope{"default", "unit"}, token); reason != "" {
			b.Fatal(reason)
		}
	}
}

func TestMetricsListenerNames(t *testing.T) {
	server := &config.Server{
		HttpManage: &config.ServerItem{Addr: ":11001", IsLog: true},
		HttpPortal: &config.ServerItem{Addr: ":12001", IsLog: true},
	}
	for name, item := range map[string]*config.ServerItem{"manage": server.HttpManage, "portal": server.HttpPortal} {
		c := proto.CloneOf(item)
		c.IsLog = false
		require.Equal(t, name, listenerName(server, c))
	}
	require.Equal(t, "http", listenerName(server, nil))
	require.Equal(t, "http", listenerName(server, &config.ServerItem{Addr: ":13001"}))
}

// Header 和 Cookie 都必须唯一。歧义、过长、损坏及跨租户的过期票均不得触发核验 RPC。
func TestStatelessRejectsInvalidTransportBeforeLookup(t *testing.T) {
	signer, keys := keyPair(t)
	now := time.Now().Unix()
	raw, err := signer.Sign("demo", "default", "unit", now, 0, 1, 0)
	require.NoError(t, err)
	other, err := signer.Sign("demo", "default", "other", now-720, 0, 1, 0)
	require.NoError(t, err)
	var calls atomic.Int32
	g := localGate(func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
		calls.Add(1)
		return nil, context.DeadlineExceeded
	})
	g.keys = keys
	for _, mode := range []string{"header", "cookie"} {
		srv := handler(g, mode)
		for _, values := range [][]string{{""}, {raw, raw}, {other}, {raw + "x"}, {strings.Repeat("a", 3073)}} {
			req := httptest.NewRequest(http.MethodGet, "https://localhost/test", nil)
			req.Header.Set(meta.TenantIDHeader, "unit")
			for _, value := range values {
				if mode == "cookie" {
					req.AddCookie(&http.Cookie{Name: keys.CookieName("demo", "default", "unit"), Value: value})
				} else {
					req.Header.Add(Header, value)
				}
			}
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code, mode)
			require.Contains(t, w.Body.String(), "TENANT_TOKEN_INVALID")
			require.Empty(t, w.Header().Get("Checked"))
			require.Empty(t, w.Header().Get(Header))
			if mode == "cookie" {
				cookies := w.Result().Cookies()
				require.Len(t, cookies, 1)
				require.Negative(t, cookies[0].MaxAge)
			}
		}
	}
	require.Zero(t, calls.Load())
}

// 跨服务共用合法票时，长票不能绕过当前服务更短的复核周期。
func TestJWTShorterLocalPolicy(t *testing.T) {
	signer, verifier := keyPair(t)
	k := scope{"default", "unit"}
	now := time.Now().Unix()
	g := &gate{project: "demo", keys: verifier, ttlSeconds: 120, calls: newIssueGroup()}
	long, err := signer.Sign("demo", k.realm, k.id, now, 0, 1, 600)
	require.NoError(t, err)
	r, reason := g.resolve(t.Context(), k, long)
	require.Empty(t, reason)
	require.Equal(t, now+120, r.claims.ExpiresAt)
	// 回源时签发方也须遵守本次明确请求的期限。
	v := localReply(k, now)
	v.Token = long
	_, reason = g.validate(k, v, now)
	require.Equal(t, unavailable, reason)
	v.Token, err = signer.Sign("demo", k.realm, k.id, now, 0, 1, 120)
	require.NoError(t, err)
	g.issue = func(context.Context, string) (*pb.IssueTenantValidityReply, error) { return v, nil }
	old, err := signer.Sign("demo", k.realm, k.id, now-120, 0, 1, 600)
	require.NoError(t, err)
	r, reason = g.resolve(t.Context(), k, old)
	require.Empty(t, reason)
	require.Equal(t, v.Token, r.token)
	_, reason = g.resolve(t.Context(), scope{"default", "other"}, old)
	require.Equal(t, "TENANT_TOKEN_INVALID", reason)
}
