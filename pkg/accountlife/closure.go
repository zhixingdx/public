package accountlife

import (
	"context"
	"errors"
	"slices"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/audit"
	"github.com/zhixingdx/public/pkg/constants"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/lang"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/middleware/caller"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	grpcmeta "google.golang.org/grpc/metadata"
)

var closureMessages = lang.NewCommonLang(nil, log.DefaultLogger)

// ValidateClosureTenants 在加载配置时拒绝平台目录、非法租户或重复授权。空名单关闭查询。
func ValidateClosureTenants(tenants []string) error {
	seen := make(map[string]bool, len(tenants))
	for _, id := range tenants {
		if !meta.ValidUnitID(id) || id == constants.AdminTenantID || seen[id] {
			return errors.New("extra.closureTenants 必须是无重复的业务租户编号")
		}
		seen[id] = true
	}
	return nil
}

// ClosureTenant 只接受购物车本身的已验证身份。用户凭证、跨项目请求和未授权租户不能探测注销记录。
func ClosureTenant(ctx context.Context, project, requested string, tenants, ids []string) (string, error) {
	source, verified := caller.FromContext(ctx)
	actor, kind := audit.ResolveActor(ctx, "")
	tenant, err := meta.GetTenantID(ctx)
	if !verified || source != "shared-cart" || actor != source || kind != "service" ||
		err != nil || project == "" || requested != project || !meta.ValidUnitID(tenant) ||
		tenant == constants.AdminTenantID || !slices.Contains(tenants, tenant) {
		return "", fault.ErrorForbidden("%s", closureMessages.GetNoPermissionMsg(ctx))
	}
	md, _ := metadata.FromServerContext(ctx)
	for _, key := range []string{
		"x-md-global-staff-id", "x-md-global-staff-tenant-id", meta.MemberIDHeader, meta.IdentityHeader,
		"x-md-global-user-id", "x-md-global-student-id", "x-md-global-auth", "authorization", "accesstoken", "cookie",
	} {
		if len(md.Values(key)) != 0 || len(grpcmeta.ValueFromIncomingContext(ctx, key)) != 0 {
			return "", fault.ErrorForbidden("%s", closureMessages.GetNoPermissionMsg(ctx))
		}
	}
	if !ValidClosureAccounts(ids) {
		return "", fault.ErrorBadRequest("%s", closureMessages.GetParameterErrorMsg(ctx))
	}
	return tenant, nil
}

// ValidClosureAccounts 供购物车和两个账号目录共同核验查询批次，禁止部分接受或静默去重。
func ValidClosureAccounts(ids []string) bool {
	if len(ids) == 0 || len(ids) > 100 {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !identity.ValidDirectoryAccountID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
