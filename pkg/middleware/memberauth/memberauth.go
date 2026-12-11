// Package memberauth 提供面向租户使用者（shared-member）的门户会话与多身份解析鉴权中间件。
package memberauth

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/samber/lo"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/api/rpcclient"
	pb "github.com/zhixingdx/public/api/shared/member/v1"
	"github.com/zhixingdx/public/pkg/dict"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type memberAuthKey struct{}

// NewMiddlewareWithConfig 基于配置中的 shared-member 地址建立成员鉴权中间件，并返回连接释放函数。
func NewMiddlewareWithConfig(addr string, rootConf *config.Config, whiteList, grayList []string, l *lang.CommonLang) (middleware.Middleware, func(), error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, nil, fmt.Errorf("门户 HTTP 须配置 shared-member 认证地址")
	}
	conn, err := rpcclient.ConnectWithConfig(addr, rootConf, string(dict.ServiceSharedMember))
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
	client := pb.NewSharedMemberManagePlusClient(conn)
	return AuthMiddle(client.VerifySession, whiteList, grayList, l), nil
}

// AuthMiddle 核验租户成员会话令牌并按 x-md-global-identity（缺省取默认身份）注入可信成员与身份上下文。
func AuthMiddle(
	verifySession func(ctx context.Context, req *pb.VerifySessionRequest, opts ...grpc.CallOption) (*pb.MemberAuthReply, error),
	whiteList []string,
	grayList []string,
	commonLang *lang.CommonLang,
) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			requestedIdentity := readRequestedIdentity(ctx)
			ctx = clearUnverifiedIdentity(auth.ClearHTTPIdentity(ctx))

			t, ok := transport.FromServerContext(ctx)
			if !ok {
				return nil, fault.ErrorBadRequest("%s", commonLang.GetRequestErrorMsg(ctx))
			}

			operation := t.Operation()
			if someList(operation, whiteList) {
				return handler(ctx, req)
			}

			isGray := someList(operation, grayList)
			if _, tErr := meta.GetTenantID(ctx); tErr != nil {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorBadRequest("%s", commonLang.GetMissingMetadataMsg(ctx, "tenantID"))
			}

			token := strings.TrimSpace(meta.OAuthAccessToken(ctx, ""))
			if token == "" {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			reply, err := verifySession(ctx, &pb.VerifySessionRequest{
				Token:     token,
				UserAgent: meta.GetUserAgent(ctx),
				Identity:  requestedIdentity,
			})
			if err != nil {
				if isGray {
					return handler(ctx, req)
				}
				return nil, err
			}
			if reply == nil || reply.Member == nil || strings.TrimSpace(reply.Member.Id) == "" ||
				reply.CurrentIdentity == nil || strings.TrimSpace(reply.CurrentIdentity.Code) == "" {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			ctx = setAuth(ctx, reply)
			ctx = meta.SetMemberID(ctx, reply.Member.Id)
			ctx = meta.SetIdentity(ctx, reply.CurrentIdentity.Code)
			return handler(ctx, req)
		}
	}
}

// VerifiedIdentityCode 仅从已核验成员会话提取当前身份，访客或不完整会话返回 false。
func VerifiedIdentityCode(ctx context.Context) (string, bool) {
	reply, _ := ctx.Value(memberAuthKey{}).(*pb.MemberAuthReply)
	if reply.GetMember().GetId() == "" || reply.GetCurrentIdentity().GetCode() == "" {
		return "", false
	}
	return reply.CurrentIdentity.Code, true
}

// GetAuth 从上下文读取已验证的成员会话及当前生效身份。
func GetAuth(ctx context.Context, commonLang *lang.CommonLang) (*pb.MemberAuthReply, error) {
	val := ctx.Value(memberAuthKey{})
	if val == nil {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	reply, ok := val.(*pb.MemberAuthReply)
	if !ok || reply == nil || reply.Member == nil || reply.Member.Id == "" {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	return reply, nil
}

// GetID 从上下文读取已验证的租户成员 ID。
func GetID(ctx context.Context, commonLang *lang.CommonLang) (string, error) {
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
func SetAuthForTest(ctx context.Context, reply *pb.MemberAuthReply) context.Context {
	if reply != nil && reply.Member != nil && reply.Member.Id != "" {
		ctx = meta.SetMemberID(ctx, reply.Member.Id)
	}
	if reply != nil && reply.CurrentIdentity != nil && reply.CurrentIdentity.Code != "" {
		ctx = meta.SetIdentity(ctx, reply.CurrentIdentity.Code)
	}
	return setAuth(ctx, reply)
}

func setAuth(ctx context.Context, reply *pb.MemberAuthReply) context.Context {
	return context.WithValue(ctx, memberAuthKey{}, reply)
}

func readRequestedIdentity(ctx context.Context) string {
	if h := strings.TrimSpace(meta.GetRequestHeaderVal(ctx, meta.IdentityHeader)); h != "" {
		return h
	}
	if md, ok := metadata.FromServerContext(ctx); ok {
		if v := strings.TrimSpace(md.Get(meta.IdentityHeader)); v != "" {
			return v
		}
	}
	return ""
}

func clearUnverifiedIdentity(ctx context.Context) context.Context {
	if incoming, ok := metadata.FromServerContext(ctx); ok {
		clean := incoming.Clone()
		for k := range clean {
			if strings.EqualFold(k, meta.IdentityHeader) {
				delete(clean, k)
			}
		}
		ctx = metadata.NewServerContext(ctx, clean)
	}
	return ctx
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
