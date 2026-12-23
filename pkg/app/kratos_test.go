package app_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/pkg/app"
	"github.com/zhixingdx/public/pkg/server"
)

func TestGRPCListenerConfig(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setting string
		invalid bool
	}{
		{name: "trusted network"},
		{name: "unknown option", setting: "mTLS: {}", invalid: true},
		{name: "null", setting: "mtls: null", invalid: true},
		{name: "empty", setting: "mtls: {}", invalid: true},
		{name: "missing key", setting: "mtls: {certFile: cert, clientCAFile: ca}", invalid: true},
		{name: "unknown certificate field", setting: "mtls: {certFile: cert, privateKey: key, clientCAFile: ca}", invalid: true},
		{name: "missing certificate files", setting: "mtls: {certFile: /missing/cert, keyFile: /missing/key, clientCAFile: /missing/ca}", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(path, []byte("server:\n  grpc:\n    addr: 127.0.0.1:0\n    "+tc.setting+"\n"), 0600))
			run := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = os.ErrInvalid
					}
				}()
				source, cfg := app.LoadFileConf(path)
				defer source.Close()
				srv, gErr := server.NewGRPCServer(cfg.Server.Grpc, nil, nil)
				if gErr != nil {
					return gErr
				}
				require.NotNil(t, srv)
				return nil
			}
			err := run()
			if tc.invalid {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestTenantValidityUnknownOption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("tenantValidity:\n  mode: local\n  httpPortal:\n    exemptOperations: [bypass]\n"), 0600))
	require.Panics(t, func() {
		source, _ := app.LoadFileConf(path)
		defer source.Close()
	})
}

// 模拟先加载精简版公共配置，再叠加业务配置。显式 false 必须覆盖原有 true，不能静默关闭业务校验。
func TestTenantValidityProjectAndOverrides(t *testing.T) {
	dir := t.TempDir()
	write := func(file, body string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(body), 0600))
	}
	write("config.yaml", "server: {name: shared-member}\nservices: {base-iam: 'iam:10006'}\n")
	write("zzz.project.yaml", "project: school-dev\ntenantValidity: {disabled: true}\n")
	write("zzzz.validity.yaml", "services: {base-subscription: 'sub:10011'}\ntenantValidity: {disabled: false, ttlSeconds: 120}\n")
	write("zzzzz.validity.jwt.yaml", "tenantValidity: {mode: header, key: 'file:///run/verifier.pem'}\n")
	source, cfg := app.LoadFileConf(dir)
	defer source.Close()
	require.Equal(t, "school-dev", cfg.GetProject())
	require.Equal(t, "shared-member", cfg.GetServer().GetName())
	require.Equal(t, map[string]string{"base-iam": "iam:10006", "base-subscription": "sub:10011"}, cfg.GetServices())
	require.False(t, cfg.GetTenantValidity().GetDisabled())
	require.EqualValues(t, 120, cfg.GetTenantValidity().GetTtlSeconds())
	require.Equal(t, "header", cfg.GetTenantValidity().GetMode())
	require.Equal(t, "file:///run/verifier.pem", cfg.GetTenantValidity().GetKey())
}
