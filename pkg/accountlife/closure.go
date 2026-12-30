package accountlife

import (
	"context"
	"errors"
	"slices"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/audit"
	"github.com/zhixingdx/public/pkg/constants"
	"github.com/zhixingdx/public/pkg/middleware/caller"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	grpcmeta "google.golang.org/grpc/metadata"
)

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
		return "", fault.ErrorForbidden("无权核实该目录的注销状态")
	}
	md, _ := metadata.FromServerContext(ctx)
	for _, key := range []string{"x-md-global-staff-id", meta.MemberIDHeader, meta.IdentityHeader, "x-md-global-user-id", "x-md-global-student-id", "x-md-global-auth", "authorization", "cookie"} {
		if len(md.Values(key)) != 0 || len(grpcmeta.ValueFromIncomingContext(ctx, key)) != 0 {
			return "", fault.ErrorForbidden("注销核实不得携带用户身份")
		}
	}
	if len(ids) == 0 || len(ids) > 100 {
		return "", fault.ErrorBadRequest("每批应有 1 至 100 个账号")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !meta.ValidUnitID(id) || len(id) > 15 || seen[id] {
			return "", fault.ErrorBadRequest("账号编号不合法或重复")
		}
		seen[id] = true
	}
	return tenant, nil
}
