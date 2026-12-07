package objectstore

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	kratosmetadata "github.com/go-kratos/kratos/v3/metadata"
	"github.com/stretchr/testify/require"
	static "github.com/zhixingdx/public/api/base/static/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type fakeStaticManageServer struct {
	static.UnimplementedBaseStaticManagePlusServer
	mu               sync.Mutex
	confirmTenantIDs []string
	accessTenantIDs  []string
	incomingTenants  [][]string
}

func (s *fakeStaticManageServer) ConfirmTemporaryUploads(ctx context.Context, req *static.ManageConfirmTemporaryUploadsRequest) (*static.ConfirmTemporaryUploadsReply, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	s.confirmTenantIDs = append(s.confirmTenantIDs, req.GetTenantID())
	s.incomingTenants = append(s.incomingTenants, md.Get(meta.TenantIDHeader))
	s.mu.Unlock()
	out := make(map[string]string, len(req.GetRequest().GetUrls()))
	for _, u := range req.GetRequest().GetUrls() {
		out[u] = u + "#manage-confirmed"
	}
	return &static.ConfirmTemporaryUploadsReply{Urls: out}, nil
}

func (s *fakeStaticManageServer) GetPrivateFileAccess(ctx context.Context, req *static.ManageGetPrivateFileAccessRequest) (*static.GetPrivateFileAccessReply, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	s.accessTenantIDs = append(s.accessTenantIDs, req.GetTenantID())
	s.incomingTenants = append(s.incomingTenants, md.Get(meta.TenantIDHeader))
	s.mu.Unlock()
	out := make(map[string]string, len(req.GetRequest().GetKeysOrURLs()))
	for _, u := range req.GetRequest().GetKeysOrURLs() {
		out[u] = u + "?sig=manage"
	}
	return &static.GetPrivateFileAccessReply{Urls: out}, nil
}

type fakeStaticPortalServer struct {
	static.UnimplementedBaseStaticPortalPlusServer
	mu              sync.Mutex
	incomingTenants []string
}

func (s *fakeStaticPortalServer) GetPrivateFileAccess(ctx context.Context, req *static.GetPrivateFileAccessRequest) (*static.GetPrivateFileAccessReply, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.mu.Lock()
	s.incomingTenants = append(s.incomingTenants, md.Get(meta.TenantIDHeader)...)
	s.mu.Unlock()
	out := make(map[string]string, len(req.GetKeysOrURLs()))
	for _, u := range req.GetKeysOrURLs() {
		out[u] = u + "?sig=portal"
	}
	return &static.GetPrivateFileAccessReply{Urls: out}, nil
}

func TestStaticStoreRoutesManageAndPortalSeparately(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	manageSrv := &fakeStaticManageServer{}
	portalSrv := &fakeStaticPortalServer{}
	static.RegisterBaseStaticManagePlusServer(srv, manageSrv)
	static.RegisterBaseStaticPortalPlusServer(srv, portalSrv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	store, cleanup, err := NewStaticStoreWithConfig(&StaticConfig{
		Endpoint: lis.Addr().String(),
		Service:  "base-iam",
	}, nil)
	require.NoError(t, err)
	t.Cleanup(cleanup)

	// 1. 门户带 x-md-global-tenantid 调用走 PortalPlus
	portalCtx := meta.ForceInjectTenantID(context.Background(), "tenant-a")
	gotPortal, err := store.PresignGetMany(portalCtx, []string{"https://s3.test/bucket/oipivot/tenant-a/a.png"}, time.Hour)
	require.NoError(t, err)
	require.Equal(t, "https://s3.test/bucket/oipivot/tenant-a/a.png?sig=portal", gotPortal["https://s3.test/bucket/oipivot/tenant-a/a.png"])
	require.Equal(t, []string{"tenant-a"}, portalSrv.incomingTenants)

	// 2. 无租户上下文的管理表读取自动走 ManagePlus（不带门户租户头）
	gotUnscoped, err := store.PresignGetMany(context.Background(), []string{"https://s3.test/bucket/oipivot/1000/logo.png"}, time.Hour)
	require.NoError(t, err)
	require.Equal(t, "https://s3.test/bucket/oipivot/1000/logo.png?sig=manage", gotUnscoped["https://s3.test/bucket/oipivot/1000/logo.png"])

	// 3. 管理端显式声明归属租户确认临时上传走 ManagePlus，且剥离 x-md-global-tenantid
	dirtyManageCtx := kratosmetadata.NewServerContext(context.Background(), kratosmetadata.New(map[string][]string{
		meta.TenantIDHeader: {"should-be-stripped"},
	}))
	confirmCtx := WithManageTenant(dirtyManageCtx, "1000")
	confirmed, err := store.ConfirmTemporaryUploads(confirmCtx, []string{"https://s3.test/bucket/temp/1000/logo.png"})
	require.NoError(t, err)
	require.Equal(t, "https://s3.test/bucket/temp/1000/logo.png#manage-confirmed", confirmed["https://s3.test/bucket/temp/1000/logo.png"])

	manageSrv.mu.Lock()
	defer manageSrv.mu.Unlock()
	require.Equal(t, []string{""}, manageSrv.accessTenantIDs)
	require.Equal(t, []string{"1000"}, manageSrv.confirmTenantIDs)
	for _, incoming := range manageSrv.incomingTenants {
		require.Empty(t, incoming)
	}
}
