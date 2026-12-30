package userauth

import (
	"context"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/samber/lo"
	pb "github.com/zhixingdx/public/api/base/user/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

// PassportMiddle 只允许没有凭证的可选登录请求匿名执行，有凭证时统一核验，不降级。
func PassportMiddle(getInfo func(context.Context, *pb.MyInfoRequest, ...grpc.CallOption) (*pb.UserAuthReply, error), public, optional []string, l *lang.CommonLang) middleware.Middleware {
	return func(next middleware.Handler) middleware.Handler {
		required := AuthMiddle(getInfo, public, nil, l)(next)
		return func(ctx context.Context, req any) (any, error) {
			if tr, ok := transport.FromServerContext(ctx); ok && someList(tr.Operation(), optional) && !meta.HasAccessTokenHeader(ctx) {
				return next(auth.ClearHTTPIdentity(ctx), req)
			}
			return required(ctx, req)
		}
	}
}

// NewReader 只把已验证的通行证会话用于身份核验，不接收调用方自报的业务身份。
func NewReader(client pb.UserInternalServiceClient) func(context.Context, *pb.MyInfoRequest, ...grpc.CallOption) (*pb.UserAuthReply, error) {
	return func(ctx context.Context, req *pb.MyInfoRequest, opts ...grpc.CallOption) (*pb.UserAuthReply, error) {
		out, err := client.GetMyInfo(ctx, &pb.GetMyInfoRequest{Token: req.Token, UserAgent: req.UserAgent}, opts...)
		if err != nil || out == nil {
			return nil, err
		}
		return &pb.UserAuthReply{User: out.User, Token: out.Token, NoPassword: out.NoPassword, IdToken: out.IdToken, OauthProvider: out.OauthProvider, OauthClientId: out.OauthClientId, OauthAccountId: out.OauthAccountId,
			AccessExpiresAt: out.AccessExpiresAt, ExpiresAt: out.ExpiresAt,
		}, nil
	}
}

// AuthMiddle 根据操作范围对接用户认证并向上下文写入身份。
func AuthMiddle(
	// 获取用户信息
	getInfo func(ctx context.Context, req *pb.MyInfoRequest, opts ...grpc.CallOption) (*pb.UserAuthReply, error),
	whiteList []string,
	grayList []string,
	commonLang *lang.CommonLang,
) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req interface{}) (reply interface{}, err error) {
			ctx = auth.ClearHTTPIdentity(ctx)
			t, b := transport.FromServerContext(ctx)
			if !b {
				return nil, fault.ErrorBadRequest("%s", commonLang.GetRequestErrorMsg(ctx))
			}

			operation := t.Operation()
			if someList(operation, whiteList) {
				return handler(ctx, req)
			}

			token := meta.GetAuthorization(ctx)
			isGray := someList(operation, grayList)
			if token == "" {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			auth, err := getInfo(ctx, &pb.MyInfoRequest{Token: token, UserAgent: meta.GetUserAgent(ctx)})
			if err != nil {
				if !isGray {
					return nil, err
				}
				return handler(ctx, req)
			}

			if auth == nil || auth.User == nil {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			user := auth.User
			ctx = setAuth(ctx, auth)
			ctx = meta.SetUserID(ctx, user.Id)
			return handler(ctx, req)
		}
	}
}

// GetAuth 读取请求上下文中已经核验的用户。
func GetAuth(ctx context.Context, commonLang *lang.CommonLang) (*pb.UserAuthReply, error) {
	// 先尝试服务内取
	val := ctx.Value(userAuthKey{})
	if val == nil {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	auth, ok := val.(*pb.UserAuthReply)
	if !ok {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	return auth, nil
}

// GetID 提取已认证用户标识，避免从请求体推断身份。
func GetID(ctx context.Context, commonLang *lang.CommonLang) (string, error) {
	auth, err := GetAuth(ctx, commonLang)
	if err != nil {
		return "", err
	}
	if auth.User == nil || auth.User.Id == "" {
		return "", fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	return auth.User.Id, nil
}

// setAuth 将认证结果绑定到当前请求上下文。
func setAuth(ctx context.Context, auth *pb.UserAuthReply) context.Context {
	return context.WithValue(ctx, userAuthKey{}, auth)
}

type userAuthKey struct{}

// someList 匹配配置中的完整操作名或允许的路径模式。
func someList(operation string, list []string) bool {
	return lo.SomeBy(list, func(white string) bool {
		if operation == white {
			return true
		}
		// 末尾泛匹配
		wLen := len(white)
		oLen := len(operation)
		if wLen > oLen {
			return false
		}
		return wLen > 1 && white[wLen-1] == '*' && operation[:wLen-1] == white[:wLen-1]
	})
}
