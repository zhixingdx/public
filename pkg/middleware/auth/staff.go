package auth

import (
	"context"
	"slices"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/samber/lo"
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

type permissionObserverKey struct{}

type permissionObserver struct {
	operation string
	observe   func(context.Context, any, error) context.Context
}

// ObserveStaffPermission 在员工认证中间件之前注册指定操作的权限结果处理器。
// 仅对直接核验该操作的请求通知一次。处理器可在业务上下文中绑定本次授权，不能改变拒绝结果。
func ObserveStaffPermission(operation string, observe func(context.Context, any, error) context.Context) middleware.Middleware {
	observer := &permissionObserver{operation: operation, observe: observe}
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if tr, ok := transport.FromServerContext(ctx); ok && tr.Operation() == operation {
				ctx = context.WithValue(ctx, permissionObserverKey{}, observer)
			}
			return next(ctx, req)
		}
	}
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
	getInfo func(ctx context.Context, req *iam.GetStaffInfoRequest, opts ...grpc.CallOption) (*iam.GetStaffInfoResponse, error),
	// 检查权限
	checkStaffPermission func(ctx context.Context, in *iam.CheckStaffPermissionRequest, opts ...grpc.CallOption) (*iam.CheckStaffPermissionResponse, error),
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
	getInfo func(ctx context.Context, req *iam.GetStaffInfoRequest, opts ...grpc.CallOption) (*iam.GetStaffInfoResponse, error),
	checkStaffPermission func(ctx context.Context, in *iam.CheckStaffPermissionRequest, opts ...grpc.CallOption) (*iam.CheckStaffPermissionResponse, error),
	whiteList []string,
	grayList []string,
	permissionWhiteList []string,
	commonLang *lang.CommonLang,
) middleware.Middleware {
	return StaffRPC{Info: getInfo, Check: checkStaffPermission}.Middleware(restrictedTenantID, ListConf{White: whiteList, Gray: grayList, PermissionWhite: permissionWhiteList}, commonLang)
}

// StaffRPC 绑定同一鉴权目录的操作。仅需要逐阶段审计的专用入口可省略 Authorize。
type StaffRPC struct {
	Authorize func(context.Context, *iam.AuthorizeStaffOperationRequest, ...grpc.CallOption) (*iam.AuthorizeStaffOperationResponse, error)
	Info      func(context.Context, *iam.GetStaffInfoRequest, ...grpc.CallOption) (*iam.GetStaffInfoResponse, error)
	Check     func(context.Context, *iam.CheckStaffPermissionRequest, ...grpc.CallOption) (*iam.CheckStaffPermissionResponse, error)
	// Audited 仅列出拒绝时仍需取得已核验身份的入口。
	Audited []string
}

// Middleware 默认一次完成普通员工授权。审计观察器必须先获得身份，组合调用失败禁止降级。
func (rpc StaffRPC) Middleware(restrictedTenantID string, list ListConf, commonLang *lang.CommonLang) middleware.Middleware {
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
			if someList(operation, list.White) {
				return handler(ctx, req)
			}

			if h := t.RequestHeader(); h != nil && len(h.Values("Authorization")) > 1 {
				return nil, fault.ErrorBadRequest("%s", commonLang.GetParameterErrorMsg(ctx))
			}
			// 可选认证只允许 IAM 使用候选单位。所有匿名分支都从无资源租户的上下文继续，
			// 仅在员工归属核验成功后才能重新注入。显式公开站点在上方独立处理。
			authCtx := ctx
			isGray := someList(operation, list.Gray)
			if isGray && restrictedTenantID == "" {
				ctx = ClearHTTPTenantID(ctx)
			}
			token := meta.GetAuthorization(ctx)
			if token == "" {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			var reqTenant string
			hasReqTenant := false
			if restrictedTenantID != "" {
				authCtx = meta.ForceInjectTenantID(ctx, restrictedTenantID)
			} else if md, _ := metadata.FromServerContext(authCtx); !IsPlatformOperation(operation) || len(md.Values(meta.TenantIDHeader)) != 0 {
				reqTenant, err = meta.GetTenantID(authCtx)
				if err != nil {
					if isGray {
						return handler(ctx, req)
					}
					return nil, fault.ErrorBadRequest("%s", commonLang.GetMissingMetadataMsg(ctx, "tenantID"))
				}
				if !meta.ValidUnitID(reqTenant) {
					return nil, fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
				}
				hasReqTenant = true
			}

			needsPermission := !isGray && !someList(operation, list.PermissionWhite)
			observer, _ := ctx.Value(permissionObserverKey{}).(*permissionObserver)
			useCombined := needsPermission && rpc.Authorize != nil && !slices.Contains(rpc.Audited, operation) && (observer == nil || observer.operation != operation)
			var auth *iam.GetStaffInfoResponse
			if useCombined {
				result, callErr := rpc.Authorize(authCtx, &iam.AuthorizeStaffOperationRequest{Token: token, UserAgent: meta.GetUserAgent(ctx), Operation: operation, PermissionPath: permissionPath(ctx, operation)})
				if callErr != nil {
					return nil, callErr
				}
				if result.GetStaff().GetTenantId() == "" {
					return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
				}
				auth = &iam.GetStaffInfoResponse{Staff: result.Staff, Token: token}
			} else {
				auth, err = rpc.Info(authCtx, &iam.GetStaffInfoRequest{Token: token, UserAgent: meta.GetUserAgent(ctx)})
			}
			if err != nil {
				if !isGray {
					return nil, err
				}
				return handler(ctx, req)
			}

			if auth == nil || auth.Staff == nil || !meta.ValidMetadataID(auth.Staff.Id) || (hasReqTenant && auth.Staff.TenantId == "") {
				if isGray {
					return handler(ctx, req)
				}
				return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
			}

			staff := auth.Staff
			staffTenant := staff.GetTenantId()
			if restrictedTenantID != "" {
				if staffTenant != restrictedTenantID {
					return nil, fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
				}
				ctx = setRestrictedTenant(ctx, restrictedTenantID)
			} else if hasReqTenant || staffTenant != "" {
				if !meta.ValidUnitID(staffTenant) || (hasReqTenant && staffTenant != reqTenant) {
					return nil, fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
				}
				ctx = meta.ForceInjectTenantID(ctx, staffTenant)
				authCtx = ctx
			}

			if !staff.Switch {
				return nil, fault.ErrorForbidden("%s", commonLang.GetAccountDisabledMsg(ctx))
			}
			if staff.GetIsChangePassword() && operation != "/base.iam.v1.IamTenantService/ChangeMyPassword" {
				fErr := fault.ErrorForbidden("%s", commonLang.GetPleaseChangePasswordMsg(ctx))
				fErr.Metadata = map[string]string{"isChangePassword": "true"}
				return auth, fErr
			}

			ctx = setAuth(ctx, auth)
			ctx = meta.SetStaffID(ctx, staff.Id)
			ctx = meta.SetStaffTenant(ctx, staffTenant)
			authCtx = setAuth(authCtx, auth)
			authCtx = meta.SetStaffID(authCtx, staff.Id)
			if isGray {
				// Gray 只负责可选认证和身份注入；业务授权由 Handler 自行完成，不能因附带有效员工 Token 反而触发 RBAC 拒绝。
				return handler(ctx, req)
			}
			if needsPermission && !useCombined {
				path := permissionPath(ctx, operation)
				has, err := rpc.Check(authCtx, &iam.CheckStaffPermissionRequest{Path: path, StaffId: staff.Id})
				if err == nil && !has.GetValue() {
					err = fault.ErrorForbidden("%s", commonLang.GetNoPermissionMsg(ctx))
				}
				if observer, ok := ctx.Value(permissionObserverKey{}).(*permissionObserver); ok && path == operation && observer.operation == operation {
					ctx = observer.observe(ctx, req, err)
				}
				if err != nil {
					return nil, err
				}
			}
			return handler(ctx, req)
		}
	}
}

// GetAuth 获取认证信息
func GetAuth(ctx context.Context, commonLang *lang.CommonLang) (*iam.GetStaffInfoResponse, error) {
	// 先尝试服务内取
	val := ctx.Value(staffAuthKey{})
	if val == nil {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	auth, ok := val.(*iam.GetStaffInfoResponse)
	if !ok {
		return nil, fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	return auth, nil
}

func GetID(ctx context.Context, commonLang *lang.CommonLang) (string, error) {
	if actor, ok := meta.ActorFromWorkload(ctx); ok && actor.Staff != "" {
		return actor.Staff, nil
	}
	auth, err := GetAuth(ctx, commonLang)
	if err != nil {
		return "", err
	}
	if auth.Staff == nil || auth.Staff.Id == "" {
		return "", fault.ErrorUnauthorized("%s", commonLang.GetPleaseLoginMsg(ctx))
	}
	return auth.Staff.Id, nil
}

// RestrictedTenantID 返回平台 HTTP 或受信 Platform 调用的员工所属租户 ID；非固定租户鉴权面返回空字符串。
func RestrictedTenantID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if actor, ok := meta.ActorFromWorkload(ctx); ok && actor.Platform {
		return actor.StaffTenant
	}
	val, _ := ctx.Value(restrictedTenantKey{}).(string)
	return val
}

// StaffTenantID 返回本次员工会话或受信员工调用的所属租户 ID；未认证时返回空字符串。
func StaffTenantID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if actor, ok := meta.ActorFromWorkload(ctx); ok && actor.Staff != "" {
		return actor.StaffTenant
	}
	if restricted := strings.TrimSpace(RestrictedTenantID(ctx)); restricted != "" {
		return restricted
	}
	if reply, ok := ctx.Value(staffAuthKey{}).(*iam.GetStaffInfoResponse); ok && reply != nil && reply.Staff != nil {
		return strings.TrimSpace(reply.Staff.GetTenantId())
	}
	return ""
}

func setAuth(ctx context.Context, auth *iam.GetStaffInfoResponse) context.Context {
	return context.WithValue(ctx, staffAuthKey{}, auth)
}

func setRestrictedTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, restrictedTenantKey{}, tenantID)
}

type staffAuthKey struct{}
type restrictedTenantKey struct{}

// IsPlatformOperation 按 Kratos 完整方法名识别平台入口，未切换服务沿用 Manage 和 ManagePlus。
func IsPlatformOperation(operation string) bool {
	serviceName, method, ok := strings.Cut(strings.TrimPrefix(operation, "/"), "/")
	return ok && method != "" && !strings.Contains(method, "/") && (strings.HasSuffix(serviceName, "PlatformService") || strings.HasSuffix(serviceName, "Manage") || strings.HasSuffix(serviceName, "ManagePlus"))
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
func SetAuthForTest(ctx context.Context, auth *iam.GetStaffInfoResponse) context.Context {
	return setAuth(ctx, auth)
}

// SetRestrictedTenantForTest 注入已验证的固定租户控制面标记供跨包测试使用，不应在生产代码调用。
func SetRestrictedTenantForTest(ctx context.Context, tenantID string) context.Context {
	return setRestrictedTenant(ctx, tenantID)
}

// IsStaffRequest 区分员工 HTTP、受信的员工 gRPC 与 Internal 调用。HTTP 仍由各自的身份中间件核验。
func IsStaffRequest(ctx context.Context) bool {
	tr, ok := transport.FromServerContext(ctx)
	if !ok {
		return false
	}
	if tr.Kind() == transport.KindHTTP {
		return true
	}
	actor, ok := meta.ActorFromWorkload(ctx)
	return tr.Kind() == transport.KindGRPC && ok && actor.Staff != ""
}

// StaffSubject 是业务用的员工归属信息，不表示登录凭据。部门信息只从本地 IAM 结果读取。
type StaffSubject struct {
	ID, TenantID, EmployeeStatus string
	Departments                  []string
}

// ActiveStaff 接收受信调用方传递的员工，或从本次已核验且启用的 HTTP 员工会话读取主体。
func ActiveStaff(ctx context.Context, commonLang *lang.CommonLang) (StaffSubject, error) {
	if a, ok := meta.ActorFromWorkload(ctx); ok && a.Staff != "" {
		return StaffSubject{ID: a.Staff, TenantID: a.StaffTenant}, nil
	}
	session, err := GetAuth(ctx, commonLang)
	if err != nil {
		return StaffSubject{}, err
	}
	staff := session.GetStaff()
	if !staff.GetSwitch() || staff.GetId() == "" {
		return StaffSubject{}, fault.ErrorForbidden("inactive staff")
	}
	return StaffSubject{ID: staff.GetId(), TenantID: staff.GetTenantId(), Departments: staff.GetDepartmentIds(), EmployeeStatus: staff.GetEmployeeStatus()}, nil
}
