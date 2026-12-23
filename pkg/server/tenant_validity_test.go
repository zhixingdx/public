package server

import (
	"context"
	"net/http/httptest"
	"testing"

	kh "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/stretchr/testify/require"
	pb "github.com/zhixingdx/public/api/base/iam/v1"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/lang"
)

// 同一份服务配置可以同时构造平台端和员工端。仅显式装配的入口校验，豁免只在该入口生效。
func TestTenantValiditySelectedByServerOption(t *testing.T) {
	cfg := &config.Config{Server: &config.Server{Name: "base-iam"}, Services: map[string]string{"base-subscription": "127.0.0.1:10011"}, Project: "test"}
	common := lang.NewCommonLang(map[string]*config.Lang{
		"zh": {Messages: []*config.LangMessage{{Id: "tenant_context_invalid", Other: "请先选择单位"}}},
	}, nil)
	newHTTP := func(opts ...HTTPOption) *kh.Server {
		s, err := NewHTTPServer(&config.ServerItem{Addr: "127.0.0.1:0"}, nil, nil, common, opts...)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, s.Stop(context.Background())) })
		for path, operation := range map[string]string{"/login": pb.OperationBaseIamPortalPlusLogin, "/menu": pb.OperationBaseIamPortalPlusMyMenu} {
			s.Route("/").GET(path, func(k kh.Context) error {
				kh.SetOperation(k, operation)
				_, err := k.Middleware(func(context.Context, any) (any, error) { k.Response().WriteHeader(204); return nil, nil })(k, nil)
				return err
			})
		}
		return s
	}
	status := func(s *kh.Server, path string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Tenant-Validity", "malformed")
		r.Header.Set("x-md-global-language", "zh")
		r.Header.Set("Accept-Language", "en")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code == 400 {
			require.Contains(t, w.Body.String(), "TENANT_CONTEXT_INVALID")
			require.Contains(t, w.Body.String(), "请先选择单位")
		}
		return w.Code
	}
	enabled := newHTTP(WithTenantValidity(cfg, pb.OperationBaseIamPortalPlusLogin))
	require.Equal(t, 204, status(enabled, "/login"))
	require.Equal(t, 400, status(enabled, "/menu"))
	require.Equal(t, 400, status(newHTTP(WithTenantValidity(cfg)), "/login"))
	require.Equal(t, 204, status(newHTTP(), "/menu"))
	cfg.TenantValidity = &config.TenantValidity{Disabled: true}
	require.Equal(t, 204, status(newHTTP(WithTenantValidity(cfg)), "/menu"))
}
