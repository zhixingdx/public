package auth_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/middleware/auth"
)

func TestSharedIAMDeduplicatesSameEndpointAndClosesIdempotently(t *testing.T) {
	cfg := &config.Config{
		Server:     &config.Server{Name: "shared-task"},
		ManageAuth: &config.Auth{Type: auth.TypeIam, Addr: "127.0.0.1:19001", TenantID: "0"},
		PortalAuth: &config.Auth{Type: auth.TypeIam, Addr: " 127.0.0.1:19001 "},
	}
	shared, cleanup := auth.NewSharedIAM(cfg)
	defer cleanup()

	c1, err := shared.Conn(cfg.ManageAuth.Addr)
	require.NoError(t, err)
	c2, err := shared.Conn(cfg.PortalAuth.Addr)
	require.NoError(t, err)
	require.Same(t, c1, c2)

	c3, err := shared.Conn("127.0.0.1:19002")
	require.NoError(t, err)
	require.NotSame(t, c1, c3)

	mw1, err := shared.Middleware(cfg.ManageAuth, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, mw1)

	cleanup()
	cleanup()
	_, err = shared.Conn("127.0.0.1:19001")
	require.ErrorContains(t, err, "已关闭")
}
