package memberauth

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/fault"
	pb "github.com/zhixingdx/public/api/shared/member/v1"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type fakeHeader http.Header

func (h fakeHeader) Get(key string) string      { return http.Header(h).Get(key) }
func (h fakeHeader) Set(key, value string)      { http.Header(h).Set(key, value) }
func (h fakeHeader) Add(key, value string)      { http.Header(h).Add(key, value) }
func (h fakeHeader) Keys() []string             { return nil }
func (h fakeHeader) Values(key string) []string { return http.Header(h).Values(key) }

type fakeTransport struct {
	op     string
	header fakeHeader
}

func (t *fakeTransport) Kind() transport.Kind            { return transport.KindHTTP }
func (t *fakeTransport) Endpoint() string                { return "http://127.0.0.1" }
func (t *fakeTransport) Operation() string               { return t.op }
func (t *fakeTransport) RequestHeader() transport.Header { return t.header }
func (t *fakeTransport) ReplyHeader() transport.Header   { return fakeHeader(http.Header{}) }

func newTestCommonLang(t *testing.T) *lang.CommonLang {
	t.Helper()
	return lang.NewCommonLang(nil, nil)
}

func TestAuthMiddleResolvesDefaultAndExplicitIdentityAndStripsSpoofing(t *testing.T) {
	cl := newTestCommonLang(t)
	var capturedIdentity string
	mw := AuthMiddle(
		func(_ context.Context, req *pb.VerifySessionRequest, _ ...grpc.CallOption) (*pb.MemberAuthReply, error) {
			capturedIdentity = req.Identity
			code := req.Identity
			if code == "" {
				code = "default"
			}
			if code == "forbidden-role" {
				return nil, fault.ErrorForbidden("identity disabled")
			}
			return &pb.MemberAuthReply{
				Token:  req.Token,
				Member: &pb.MemberView{Id: "m-100", Switch: true},
				CurrentIdentity: &pb.IdentityView{
					Id:       "id-1",
					MemberID: "m-100",
					Code:     code,
					Switch:   true,
					Nickname: "小王",
				},
			}, nil
		},
		[]string{"/public/op"},
		[]string{"/gray/op"},
		cl,
	)

	// 1. 白名单必须剥离客户端伪造的 member-id 与未核验的 identity。
	hdr := http.Header{}
	hdr.Set("x-md-global-identity", "spoofed")
	whiteCtx := transport.NewServerContext(
		metadata.NewServerContext(context.Background(), metadata.Metadata{
			meta.TenantIDHeader: {"tenant-a"},
			meta.MemberIDHeader: {"spoofed-member"},
			meta.IdentityHeader: {"spoofed"},
		}),
		&fakeTransport{op: "/public/op", header: fakeHeader(hdr)},
	)
	_, err := mw(func(ctx context.Context, _ any) (any, error) {
		_, mErr := meta.GetRequiredMemberID(ctx)
		require.Error(t, mErr)
		ident, _ := meta.GetIdentity(ctx)
		require.Empty(t, ident)
		return "ok", nil
	})(whiteCtx, nil)
	require.NoError(t, err)

	// 2. 未传 x-md-global-identity 时自动回退至默认身份 default。
	loginHdr := http.Header{}
	loginHdr.Set("Authorization", "Bearer tok-123")
	authCtx := transport.NewServerContext(
		metadata.NewServerContext(context.Background(), metadata.Metadata{
			meta.TenantIDHeader: {"tenant-a"},
			meta.MemberIDHeader: {"attacker-id"},
		}),
		&fakeTransport{op: "/portal/my/info", header: fakeHeader(loginHdr)},
	)
	_, err = mw(func(ctx context.Context, _ any) (any, error) {
		mid, mErr := GetID(ctx, cl)
		require.NoError(t, mErr)
		require.Equal(t, "m-100", mid)
		ident, iErr := GetCurrentIdentity(ctx, cl)
		require.NoError(t, iErr)
		require.Equal(t, "default", ident.Code)
		metaIdent, _ := meta.GetIdentity(ctx)
		require.Equal(t, "default", metaIdent)
		// 派生到另一资源租户的上下文不能复用本次验证的成员及身份。
		other := meta.ForceInjectTenantID(ctx, "tenant-b")
		_, err := GetID(other, cl)
		require.True(t, fault.IsUnauthorized(err))
		_, err = GetCurrentIdentity(other, cl)
		require.True(t, fault.IsUnauthorized(err))
		_, verified := VerifiedIdentityCode(other)
		require.False(t, verified)
		code, verified := VerifiedIdentityCode(ctx)
		require.True(t, verified)
		require.Equal(t, "default", code)
		return "ok", nil
	})(authCtx, nil)
	require.NoError(t, err)
	require.Equal(t, "", capturedIdentity)

	// 3. 显式传 x-md-global-identity: rider 时透传校验并注入 rider。
	riderHdr := http.Header{}
	riderHdr.Set("Authorization", "Bearer tok-123")
	riderHdr.Set("x-md-global-identity", "rider")
	riderCtx := transport.NewServerContext(
		metadata.NewServerContext(context.Background(), metadata.Metadata{
			meta.TenantIDHeader: {"tenant-a"},
		}),
		&fakeTransport{op: "/portal/my/info", header: fakeHeader(riderHdr)},
	)
	_, err = mw(func(ctx context.Context, _ any) (any, error) {
		ident, iErr := GetCurrentIdentity(ctx, cl)
		require.NoError(t, iErr)
		require.Equal(t, "rider", ident.Code)
		return "ok", nil
	})(riderCtx, nil)
	require.NoError(t, err)
	require.Equal(t, "rider", capturedIdentity)

	// 4. 传入未拥有或已停用的身份时拒绝访问。
	badHdr := http.Header{}
	badHdr.Set("Authorization", "Bearer tok-123")
	badHdr.Set("x-md-global-identity", "forbidden-role")
	badCtx := transport.NewServerContext(
		metadata.NewServerContext(context.Background(), metadata.Metadata{
			meta.TenantIDHeader: {"tenant-a"},
		}),
		&fakeTransport{op: "/portal/my/info", header: fakeHeader(badHdr)},
	)
	_, err = mw(func(ctx context.Context, _ any) (any, error) {
		return "unexpected", nil
	})(badCtx, nil)
	require.Error(t, err)
	require.True(t, fault.IsForbidden(err))

	// 5. gray 接口未携带认证头时按匿名放行；携带畸形或失效令牌时严禁降级为匿名。
	anonGrayCtx := transport.NewServerContext(
		metadata.NewServerContext(context.Background(), metadata.Metadata{
			meta.TenantIDHeader: {"tenant-a"},
		}),
		&fakeTransport{op: "/gray/op", header: fakeHeader(http.Header{})},
	)
	_, err = mw(func(ctx context.Context, _ any) (any, error) {
		_, verified := VerifiedIdentityCode(ctx)
		require.False(t, verified)
		return "ok", nil
	})(anonGrayCtx, nil)
	require.NoError(t, err)

	blankBearerHdr := http.Header{}
	blankBearerHdr.Set("Authorization", "Bearer   ")
	blankBearerGrayCtx := transport.NewServerContext(
		metadata.NewServerContext(context.Background(), metadata.Metadata{
			meta.TenantIDHeader: {"tenant-a"},
		}),
		&fakeTransport{op: "/gray/op", header: fakeHeader(blankBearerHdr)},
	)
	_, err = mw(func(context.Context, any) (any, error) {
		return "unexpected-anonymous-fallback", nil
	})(blankBearerGrayCtx, nil)
	require.Error(t, err)
	require.True(t, fault.IsUnauthorized(err))

	failedVerifyGrayCtx := transport.NewServerContext(
		metadata.NewServerContext(context.Background(), metadata.Metadata{
			meta.TenantIDHeader: {"tenant-a"},
		}),
		&fakeTransport{op: "/gray/op", header: fakeHeader(badHdr)},
	)
	_, err = mw(func(context.Context, any) (any, error) {
		return "unexpected-anonymous-fallback", nil
	})(failedVerifyGrayCtx, nil)
	require.Error(t, err)
	require.True(t, fault.IsForbidden(err))
}
