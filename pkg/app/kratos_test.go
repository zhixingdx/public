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
