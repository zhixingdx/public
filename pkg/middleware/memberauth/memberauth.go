// Package memberauth 提供面向租户使用者（shared-member）的门户会话与多身份解析鉴权中间件。
package memberauth

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/samber/lo"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/api/rpcclient"
	pb "github.com/zhixingdx/public/api/shared/member/v1"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type memberAuthKey struct{}

// verifiedSession 将成员认证结果绑定到 VerifySession 已核验的资源租户。
type verifiedSession struct {
	tenantID string
	reply    *pb.VerifySessionResponse
}

// NewMiddlewareWithConfig 基于配置中的 shared-member 地址建立成员鉴权中间件，并返回连接释放函数。
func NewMiddlewareWithConfig(addr string, rootConf *config.Config, whiteList, grayList []string, l *lang.CommonLang) (middleware.Middleware, func(), error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, nil, fmt.Errorf("门户 HTTP 须配置 shared-member 认证地址")
	}
	conn, err := rpcclient.ConnectWithConfig(addr, rootConf, "shared-member")
	if err != nil {
		return nil, nil, err
	}
	mw, err := NewMiddlewareWithConn(conn, whiteList, grayList, l)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return mw, func() { _ = conn.Close() }, nil
}

// NewMiddlewareWithConn 复用已有 shared-member gRPC 连接构建成员鉴权中间件。
func NewMiddlewareWithConn(conn *grpc.ClientConn, whiteList, grayList []string, l *lang.CommonLang) (middleware.Middleware, error) {
	if conn == nil {
		return nil, fmt.Errorf("shared-member 认证连接不能为空")
	}
	client := pb.NewMemberInternalServiceClient(conn)
	return AuthMiddle(client.VerifySession, whiteList, grayList, l), nil
}

// AuthMiddle 核验租户成员会话令牌并按 x-md-global-identity（缺省取默认身份）注入可信成员与身份上下文。
func AuthMiddle(
	verifySession func(ctx context.Context, req *pb.VerifySessionRequest, opts ...grpc.CallOption) (*pb.VerifySessionResponse, error),
	whiteList []string,
	grayList []string,
	commonLang *lang.CommonLang,
) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			ctx = auth.ClearHTTPIdentity(ctx)

			t, ok := transport.FromServerContext(ctx)
			if !ok {
				return nil, fault.ErrorBadRequest("%s", commonLang.GetRequestErrorMsg(ctx))
			}

			operation := t.Operation()
			if someList(operation, whiteList) {
				return handler(ctx, req)
			}

			isGray := someList(operation, grayList)
			tenantID, tErr := meta.GetTenantID(ctx)
			if tErr != nil || !meta.ValidUnitID(tenantID) {
				if isGray && tErr != nil && !meta.HasAccessTokenHeader(ctx) {
					return handler(ctx, req)
				}
				return nil, fault.ErrorBadRequest("%s", commonLang.GetMissingMetadataMsg(ctx, "tenantID"))
			}

			token := strings.TrimSpace(meta.OAuthAccessToken(ctx, ""))
			if token == "" {
				if isGray && !meta.HasAccessTokenHeader(ctx) {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			// 只接受本次 HTTP 请求的单个选择，不能把传播元数据当作用户选择。
			var requestedIdentity string
			selectors := t.RequestHeader().Values(meta.IdentityHeader)
			if len(selectors) > 1 || len(selectors) == 1 && !identity.ValidMemberIdentityCode(selectors[0]) {
				return nil, fault.ErrorBadRequest("%s", commonLang.GetParameterErrorMsg(ctx))
			}
			if len(selectors) == 1 {
				requestedIdentity = selectors[0]
			}
			reply, err := verifySession(ctx, &pb.VerifySessionRequest{
				Token:     token,
				UserAgent: meta.GetUserAgent(ctx),
				Identity:  requestedIdentity,
			})
			if err != nil {
				return nil, err
			}
			if reply == nil || reply.Member == nil || strings.TrimSpace(reply.Member.Id) == "" ||
				reply.CurrentIdentity == nil || strings.TrimSpace(reply.CurrentIdentity.Code) == "" ||
				!reply.Member.Switch || !reply.CurrentIdentity.Switch || reply.CurrentIdentity.MemberId != reply.Member.Id ||
				requestedIdentity != "" && requestedIdentity != reply.CurrentIdentity.Code {
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			ctx = context.WithValue(ctx, memberAuthKey{}, verifiedSession{tenantID: tenantID, reply: reply})
			ctx = meta.SetMemberID(ctx, reply.Member.Id)
			ctx = meta.SetIdentity(ctx, reply.CurrentIdentity.Code)
			return handler(ctx, req)
		}
	}
}

// VerifiedIdentityCode 从成员会话或受信的成员调用提取当前身份，访客或不完整会话返回 false。
func VerifiedIdentityCode(ctx context.Context) (string, bool) {
	if actor, ok := meta.ActorFromWorkload(ctx); ok && actor.Member != "" && identity.ValidMemberIdentityCode(actor.Identity) {
		return actor.Identity, true
	}
	reply := verifiedReply(ctx)
	// 业务通常另取元数据中的成员 ID 作为资产所有者，派生上下文不能换人复用身份。
	id, err := meta.GetRequiredMemberID(ctx)
	if err != nil || reply.GetMember().GetId() != id || reply.GetCurrentIdentity().GetCode() == "" {
		return "", false
	}
	return reply.CurrentIdentity.Code, true
}

// GetAuth 从上下文读取已验证的成员会话及当前生效身份。
func GetAuth(ctx context.Context, commonLang *lang.CommonLang) (*pb.VerifySessionResponse, error) {
	reply := verifiedReply(ctx)
	if reply.GetMember().GetId() == "" {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	return reply, nil
}

// GetID 从上下文读取已验证的租户成员 ID。
func GetID(ctx context.Context, commonLang *lang.CommonLang) (string, error) {
	if actor, ok := meta.ActorFromWorkload(ctx); ok && actor.Member != "" {
		return actor.Member, nil
	}
	reply, err := GetAuth(ctx, commonLang)
	if err != nil {
		return "", err
	}
	return reply.Member.Id, nil
}

// GetCurrentIdentity 从上下文读取本次请求已解析生效的成员身份视图。
func GetCurrentIdentity(ctx context.Context, commonLang *lang.CommonLang) (*pb.IdentityView, error) {
	reply, err := GetAuth(ctx, commonLang)
	if err != nil {
		return nil, err
	}
	if reply.CurrentIdentity == nil || reply.CurrentIdentity.Code == "" {
		return nil, fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
	}
	return reply.CurrentIdentity, nil
}

// SetAuthForTest 供单元测试注入已验证的成员认证上下文，生产代码禁止调用。
func SetAuthForTest(ctx context.Context, reply *pb.VerifySessionResponse) context.Context {
	if reply != nil && reply.Member != nil && reply.Member.Id != "" {
		ctx = meta.SetMemberID(ctx, reply.Member.Id)
	}
	if reply != nil && reply.CurrentIdentity != nil && reply.CurrentIdentity.Code != "" {
		ctx = meta.SetIdentity(ctx, reply.CurrentIdentity.Code)
	}
	tenantID, _ := meta.GetTenantID(ctx)
	return context.WithValue(ctx, memberAuthKey{}, verifiedSession{tenantID: tenantID, reply: reply})
}

func verifiedReply(ctx context.Context) *pb.VerifySessionResponse {
	session, ok := ctx.Value(memberAuthKey{}).(verifiedSession)
	if !ok {
		return nil
	}
	tenantID, err := meta.GetTenantID(ctx)
	if err != nil || session.tenantID != tenantID {
		return nil
	}
	return session.reply
}

func someList(operation string, list []string) bool {
	return lo.SomeBy(list, func(pattern string) bool {
		if operation == pattern {
			return true
		}
		pLen := len(pattern)
		oLen := len(operation)
		if pLen > oLen {
			return false
		}
		return pLen > 1 && pattern[pLen-1] == '*' && operation[:pLen-1] == pattern[:pLen-1]
	})
}
