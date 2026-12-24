package auth

import (
	"context"
	"testing"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/apicommon/v1"
	iam "github.com/zhixingdx/public/api/base/iam/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type stubHeader map[string][]string

func (h stubHeader) Get(key string) string {
	vals := h[key]
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}
func (h stubHeader) Set(key, value string) { h[key] = []string{value} }
func (h stubHeader) Add(key, value string) { h[key] = append(h[key], value) }
func (h stubHeader) Keys() []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	return keys
}
func (h stubHeader) Values(key string) []string { return h[key] }

type stubTransport struct {
	operation string
	header    stubHeader
}

func (s *stubTransport) Kind() transport.Kind            { return transport.KindHTTP }
func (s *stubTransport) Endpoint() string                { return "http://127.0.0.1" }
func (s *stubTransport) Operation() string               { return s.operation }
func (s *stubTransport) RequestHeader() transport.Header { return s.header }
func (s *stubTransport) ReplyHeader() transport.Header   { return stubHeader{} }

func newTestCtx(op, authHeader string, md metadata.Metadata) context.Context {
	hdr := stubHeader{}
	if authHeader != "" {
		hdr.Set("Authorization", authHeader)
	}
	ctx := transport.NewServerContext(context.Background(), &stubTransport{operation: op, header: hdr})
	if md != nil {
		ctx = metadata.NewServerContext(ctx, md)
	}
	return ctx
}

// TestAuthMiddleWithTenantManageRestrictsToConfiguredTenantWithoutPollutingBusinessCtx 验证管理端固定向配置租户鉴权，且下游业务上下文不残留客户端或管理租户报头。
func TestAuthMiddleWithTenantManageRestrictsToConfiguredTenantWithoutPollutingBusinessCtx(t *testing.T) {
	commonLang := lang.NewCommonLang(nil, nil)
	var seenInfoTenant, seenPermTenant string
	mw := AuthMiddleWithTenant(
		"1000",
		func(ctx context.Context, req *iam.StaffInfoRequest, _ ...grpc.CallOption) (*iam.AuthReply, error) {
			tid, err := meta.GetTenantID(ctx)
			require.NoError(t, err)
			seenInfoTenant = tid
			if req.GetToken() == "Bearer tenant-2001-token" {
				return nil, fault.ErrorUnauthorized("wrong tenant session")
			}
			return &iam.AuthReply{Staff: &iam.StaffDetailReply{Id: "staff-1000", TenantID: "1000", Switch: true}}, nil
		},
		func(ctx context.Context, req *iam.CheckStaffPermissionRequest, _ ...grpc.CallOption) (*apicommon.Bool, error) {
			tid, err := meta.GetTenantID(ctx)
			require.NoError(t, err)
			seenPermTenant = tid
			return &apicommon.Bool{Value: true}, nil
		},
		[]string{"/test.Manage/Health"},
		nil,
		nil,
		commonLang,
	)

	// 1. 客户端伪造 x-md-global-tenantid=2001 与 x-md-global-staff-id，携带 1000 令牌仍按 1000 鉴权，下游业务 ctx 不含 x-md-global-tenantid。
	ctx := newTestCtx("/test.Manage/List", "Bearer platform-token", metadata.Metadata{
		meta.TenantIDHeader:      {"2001"},
		"x-md-global-staff-id":   {"forged"},
		"x-md-global-service-id": {"forged-svc"},
	})
	_, err := mw(func(downstream context.Context, _ any) (any, error) {
		_, tErr := meta.GetTenantID(downstream)
		require.Error(t, tErr, "无租户表或跨租户管理下游不应残留租户报头")
		staffID, sErr := meta.GetStaffID(downstream)
		require.Nil(t, sErr)
		require.Equal(t, "staff-1000", staffID)
		require.Equal(t, "1000", RestrictedTenantID(downstream))
		md, _ := metadata.FromServerContext(downstream)
		require.Empty(t, md.Values("x-md-global-service-id"))
		return "ok", nil
	})(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, "1000", seenInfoTenant)
	require.Equal(t, "1000", seenPermTenant)

	// 2. 租户 2001 员工伪造请求头企图调用管理端：在 1000 作用域下会话校验失败返回 401。
	forgedCtx := newTestCtx("/test.Manage/List", "Bearer tenant-2001-token", metadata.Metadata{
		meta.TenantIDHeader: {"2001"},
	})
	_, err = mw(func(context.Context, any) (any, error) {
		t.Fatal("不应放行非平台租户令牌")
		return nil, nil
	})(forgedCtx, nil)
	require.Equal(t, 401, kerrors.Code(err))

	// 3. 白名单路由同样清除伪造主体与租户报头。
	whiteCtx := newTestCtx("/test.Manage/Health", "", metadata.Metadata{
		meta.TenantIDHeader:    {"2001"},
		"x-md-global-staff-id": {"forged"},
	})
	_, err = mw(func(downstream context.Context, _ any) (any, error) {
		_, sErr := meta.GetStaffID(downstream)
		require.Error(t, sErr)
		_, tErr := meta.GetTenantID(downstream)
		require.Error(t, tErr)
		return "ok", nil
	})(whiteCtx, nil)
	require.NoError(t, err)
}

// TestAuthMiddlePortalValidatesRequestTenantAndStaffConsistency 验证门户端拒绝缺失或歧义租户报头，并校验员工所属租户一致。
func TestAuthMiddlePortalValidatesRequestTenantAndStaffConsistency(t *testing.T) {
	commonLang := lang.NewCommonLang(nil, nil)
	iamCalled := false
	mw := AuthMiddle(
		func(ctx context.Context, _ *iam.StaffInfoRequest, _ ...grpc.CallOption) (*iam.AuthReply, error) {
			iamCalled = true
			return &iam.AuthReply{Staff: &iam.StaffDetailReply{Id: "staff-a", TenantID: "tenant-a", Switch: true}}, nil
		},
		func(permCtx context.Context, _ *iam.CheckStaffPermissionRequest, _ ...grpc.CallOption) (*apicommon.Bool, error) {
			actor, actorErr := GetAuth(permCtx, commonLang)
			require.Nil(t, actorErr)
			require.Equal(t, "staff-a", actor.GetStaff().GetId())
			staffID, staffErr := meta.GetStaffID(permCtx)
			require.Nil(t, staffErr)
			require.Equal(t, "staff-a", staffID)
			return &apicommon.Bool{Value: true}, nil
		},
		nil,
		nil,
		nil,
		commonLang,
	)

	// 歧义租户报头在访问 IAM 前拒绝。
	ambiguous := newTestCtx("/test.Portal/List", "Bearer tok", metadata.Metadata{
		meta.TenantIDHeader: {"tenant-a", "tenant-b"},
	})
	_, err := mw(func(context.Context, any) (any, error) { return nil, nil })(ambiguous, nil)
	require.Equal(t, 400, kerrors.Code(err))
	require.False(t, iamCalled)

	// 请求租户与返回员工租户不一致时拒绝。
	mismatch := newTestCtx("/test.Portal/List", "Bearer tok", metadata.Metadata{
		meta.TenantIDHeader: {"tenant-b"},
	})
	_, err = mw(func(context.Context, any) (any, error) { return nil, nil })(mismatch, nil)
	require.Equal(t, 403, kerrors.Code(err))

	// 一致时放行且下游保留员工租户。
	valid := newTestCtx("/test.Portal/List", "Bearer tok", metadata.Metadata{
		meta.TenantIDHeader: {"tenant-a"},
	})
	_, err = mw(func(downstream context.Context, _ any) (any, error) {
		tid, tErr := meta.GetTenantID(downstream)
		require.NoError(t, tErr)
		require.Equal(t, "tenant-a", tid)
		require.Empty(t, RestrictedTenantID(downstream))
		return "ok", nil
	})(valid, nil)
	require.NoError(t, err)
}

// 复用业务权限时，白名单、真实路由和认证主体不能被改写。
func TestStaffPermissionAliasChecksOnlyMatchingOperation(t *testing.T) {
	const issue = "/portal/Issue"
	const add = "/portal/Add"
	const edit = "/portal/Edit"
	var checked string
	authMiddleware := AuthMiddle(
		func(ctx context.Context, _ *iam.StaffInfoRequest, _ ...grpc.CallOption) (*iam.AuthReply, error) {
			return &iam.AuthReply{Staff: &iam.StaffDetailReply{Id: "staff", TenantID: "tenant", Switch: true}}, nil
		},
		func(ctx context.Context, q *iam.CheckStaffPermissionRequest, _ ...grpc.CallOption) (*apicommon.Bool, error) {
			checked = q.Path
			require.Equal(t, "staff", q.StaffID)
			return &apicommon.Bool{Value: q.Path == add}, nil
		}, nil, nil, []string{add}, lang.NewCommonLang(nil, nil))
	for _, tc := range []struct {
		op, alias, want string
		ok              bool
	}{
		{issue, add, add, true}, {issue, edit, edit, false}, {issue, "", issue, false}, {edit, add, edit, false},
	} {
		checked = ""
		ctx := newTestCtx(tc.op, "Bearer staff", metadata.Metadata{meta.TenantIDHeader: {"tenant"}})
		ctx = WithPermissionAlias(ctx, issue, tc.alias)
		_, err := authMiddleware(func(ctx context.Context, req any) (any, error) {
			require.True(t, tc.ok)
			tr, _ := transport.FromServerContext(ctx)
			require.Equal(t, issue, tr.Operation())
			return nil, nil
		})(ctx, nil)
		require.Equal(t, tc.ok, err == nil, tc)
		require.Equal(t, tc.want, checked)
	}
}
