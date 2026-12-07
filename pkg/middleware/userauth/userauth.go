package userauth

import (
	"context"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/samber/lo"
	pb "github.com/zhixingdx/public/api/base/user/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

func AuthMiddle(
	// 获取用户信息
	getInfo func(ctx context.Context, req *pb.MyInfoRequest, opts ...grpc.CallOption) (*pb.UserAuthReply, error),
	whiteList []string,
	grayList []string,
	commonLang *lang.CommonLang,
) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req interface{}) (reply interface{}, err error) {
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

func setAuth(ctx context.Context, auth *pb.UserAuthReply) context.Context {
	return context.WithValue(ctx, userAuthKey{}, auth)
}

type userAuthKey struct{}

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
