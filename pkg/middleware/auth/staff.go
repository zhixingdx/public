package auth

import (
	"context"
	"strings"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/samber/lo"
	"github.com/zhixingdx/public/api/apicommon/v1"
	iam "github.com/zhixingdx/public/api/base/iam/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type permissionAliasKey struct{}

type permissionAlias struct {
	operation string
	target    string
}

// WithPermissionAlias 仅为指定入口复用一条已声明的 IAM 操作权限。
// 业务端必须从固定操作清单选择目标，禁止传入客户端提供的任意路径。
// 它不影响登录、匿名白名单、强制改密、租户检查、原始操作名或审计。
func WithPermissionAlias(ctx context.Context, operation, target string) context.Context {
	return context.WithValue(ctx, permissionAliasKey{}, permissionAlias{operation: operation, target: target})
}

func permissionPath(ctx context.Context, operation string) string {
	alias, ok := ctx.Value(permissionAliasKey{}).(permissionAlias)
	if ok && alias.operation == operation && alias.target != "" {
		return alias.target
	}
	return operation
}

func AuthMiddle(
	// 获取用户信息
	getInfo func(ctx context.Context, req *iam.StaffInfoRequest, opts ...grpc.CallOption) (*iam.AuthReply, error),
	// 检查权限
	checkStaffPermission func(ctx context.Context, in *iam.CheckStaffPermissionRequest, opts ...grpc.CallOption) (*apicommon.Bool, error),
	whiteList []string,
	grayList []string,
	permissionWhiteList []string,
	commonLang *lang.CommonLang,
) middleware.Middleware {
	return AuthMiddleWithTenant("", getInfo, checkStaffPermission, whiteList, grayList, permissionWhiteList, commonLang)
}

// AuthMiddleWithTenant 执行员工身份与操作权限校验。
// 当 restrictedTenantID 非空时（管理端），统一用局部子上下文向 IAM 查验该租户员工并拒绝其他租户，不向业务 ctx 注入资源租户；
// 当 restrictedTenantID 为空时（门户端），要求请求上下文携带唯一合法租户并校验与员工所属租户一致。
func AuthMiddleWithTenant(
	restrictedTenantID string,
	getInfo func(ctx context.Context, req *iam.StaffInfoRequest, opts ...grpc.CallOption) (*iam.AuthReply, error),
	checkStaffPermission func(ctx context.Context, in *iam.CheckStaffPermissionRequest, opts ...grpc.CallOption) (*apicommon.Bool, error),
	whiteList []string,
	grayList []string,
	permissionWhiteList []string,
	commonLang *lang.CommonLang,
) middleware.Middleware {
	restrictedTenantID = strings.TrimSpace(restrictedTenantID)
	if restrictedTenantID != "" && !meta.ValidTenantID(restrictedTenantID) {
		panic("IAM 认证配置的 tenantID 非法")
	}
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req interface{}) (reply interface{}, err error) {
			ctx = ClearHTTPIdentity(ctx)
			if restrictedTenantID != "" {
				ctx = ClearHTTPTenantID(ctx)
			}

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

			authCtx := ctx
			var reqTenant string
			hasReqTenant := false
			if restrictedTenantID != "" {
				authCtx = meta.ForceInjectTenantID(ctx, restrictedTenantID)
			} else if !isManageOperation(operation) {
				reqTenant, err = meta.GetTenantID(ctx)
				if err != nil {
					if isGray {
						return handler(ctx, req)
					}
					return nil, fault.ErrorBadRequest("%s", commonLang.GetMissingMetadataMsg(ctx, "tenantID"))
				}
				hasReqTenant = true
			} else if tid, tErr := meta.GetTenantID(ctx); tErr == nil {
				reqTenant = tid
				hasReqTenant = true
			}

			auth, err := getInfo(authCtx, &iam.StaffInfoRequest{Token: token, UserAgent: meta.GetUserAgent(ctx)})
			if err != nil {
				if !isGray {
					return nil, err
				}
				return handler(ctx, req)
			}

			if auth == nil || auth.Staff == nil || (restrictedTenantID != "" && strings.TrimSpace(auth.Staff.Id) == "") {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			staff := auth.Staff
			staffTenant := strings.TrimSpace(staff.GetTenantID())
			if restrictedTenantID != "" {
				if staffTenant != restrictedTenantID {
					return nil, fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
				}
				ctx = setRestrictedTenant(ctx, restrictedTenantID)
			} else if staffTenant != "" {
				if !meta.ValidTenantID(staffTenant) || (hasReqTenant && staffTenant != reqTenant) {
					return nil, fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
				}
				ctx = meta.ForceInjectTenantID(ctx, staffTenant)
				authCtx = ctx
			}

			if !staff.Switch {
				return nil, fault.ErrorForbidden("%s", commonLang.GetAccountDisabledMsg(ctx))
			}
			if staff.GetIsChangePassword() && operation != "/api.base.iam.BaseIamPortalPlus/ChangePassword" {
				fErr := fault.ErrorForbidden("%s", commonLang.GetPleaseChangePasswordMsg(ctx))
				fErr.Metadata = map[string]string{"isChangePassword": "true"}
				return auth, fErr
			}

			ctx = setAuth(ctx, auth)
			ctx = meta.SetStaffID(ctx, staff.Id)
			authCtx = setAuth(authCtx, auth)
			authCtx = meta.SetStaffID(authCtx, staff.Id)
			if isGray {
				// Gray 只负责可选认证和身份注入；业务授权由 Handler 自行完成，不能因附带有效员工 Token 反而触发 RBAC 拒绝。
				return handler(ctx, req)
			}
			if !someList(operation, permissionWhiteList) {
				has, err := checkStaffPermission(authCtx, &iam.CheckStaffPermissionRequest{Path: permissionPath(ctx, operation), StaffID: staff.Id})
				if err != nil {
					return nil, err
				}
				if !has.GetValue() {
					return nil, fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
				}
			}
			return handler(ctx, req)
		}
	}
}

// GetAuth 获取认证信息
func GetAuth(ctx context.Context, commonLang *lang.CommonLang) (*iam.AuthReply, error) {
	// 先尝试服务内取
	val := ctx.Value(staffAuthKey{})
	if val == nil {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	auth, ok := val.(*iam.AuthReply)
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
	if auth.Staff == nil || auth.Staff.Id == "" {
		return "", fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	return auth.Staff.Id, nil
}

// RestrictedTenantID 返回当前请求由固定租户鉴权中间件验证通过的控制面租户 ID；非固定租户鉴权面返回空字符串。
func RestrictedTenantID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	val, _ := ctx.Value(restrictedTenantKey{}).(string)
	return val
}

// StaffTenantID 返回当前上下文已通过 IAM 认证的员工所属租户 ID；未认证时返回空字符串。
func StaffTenantID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if restricted := strings.TrimSpace(RestrictedTenantID(ctx)); restricted != "" {
		return restricted
	}
	if reply, ok := ctx.Value(staffAuthKey{}).(*iam.AuthReply); ok && reply != nil && reply.Staff != nil {
		return strings.TrimSpace(reply.Staff.GetTenantID())
	}
	return ""
}

func setAuth(ctx context.Context, auth *iam.AuthReply) context.Context {
	return context.WithValue(ctx, staffAuthKey{}, auth)
}

func setRestrictedTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, restrictedTenantKey{}, tenantID)
}

type staffAuthKey struct{}
type restrictedTenantKey struct{}

// isManageOperation 判断 Kratos 操作名是否属于 Manage / ManagePlus 服务面。
func isManageOperation(operation string) bool {
	serviceName, _, ok := strings.Cut(strings.TrimPrefix(operation, "/"), "/")
	return ok && (strings.HasSuffix(serviceName, "Manage") || strings.HasSuffix(serviceName, "ManagePlus"))
}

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

// SetAuthForTest 注入已认证上下文供跨包测试使用，不应在生产代码调用。
func SetAuthForTest(ctx context.Context, auth *iam.AuthReply) context.Context {
	return setAuth(ctx, auth)
}

// SetRestrictedTenantForTest 注入已验证的固定租户控制面标记供跨包测试使用，不应在生产代码调用。
func SetRestrictedTenantForTest(ctx context.Context, tenantID string) context.Context {
	return setRestrictedTenant(ctx, tenantID)
}
