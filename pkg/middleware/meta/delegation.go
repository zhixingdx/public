package meta

import (
	"context"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/api/fault"
)

// staffTenantKey 传递员工所属单位。平台员工操作的资源租户可以是另一个单位。
const staffTenantKey = "staff-tenant-id"

type actorKey struct{}

// WorkloadActor 记录受信工作负载传递的业务主体，不包含用户会话或令牌。
type WorkloadActor struct {
	Staff, Member, Identity, StaffTenant string
	Platform                             bool
	tenant, realm                        string
}

// SetStaffTenant 传递员工所属单位，不修改目标资源租户。
func SetStaffTenant(ctx context.Context, tenant string) context.Context {
	return SetValue(ctx, staffTenantKey, tenant)
}

// BindWorkloadActor 仅在工作负载认证完成后由受众入口调用。探活和公开读取可不携带人员身份。
func BindWorkloadActor(ctx context.Context, service string) (context.Context, error) {
	actor := WorkloadActor{Platform: strings.HasSuffix(service, "PlatformService")}
	member := strings.HasSuffix(service, "MemberService")
	if !member && !actor.Platform && !strings.HasSuffix(service, "TenantService") {
		return nil, fault.ErrorBadRequest("invalid workload service")
	}
	md, _ := metadata.FromServerContext(ctx)
	if member && len(md.Values(MemberIDHeader)) == 0 || !member && len(md.Values(globalPrefix+staffIDKey)) == 0 {
		return ctx, nil
	}
	if !readActor(ctx, md, &actor, member) {
		return nil, fault.ErrorBadRequest("invalid workload actor metadata")
	}
	return context.WithValue(ctx, actorKey{}, actor), nil
}

func readActor(ctx context.Context, md metadata.Metadata, actor *WorkloadActor, member bool) bool {
	tenant, err := GetTenantID(ctx)
	if err != nil && (!actor.Platform || len(md.Values(TenantIDHeader)) != 0) {
		return false
	}
	realm, realmErr := GetRealm(ctx)
	if realmErr != nil || len(md.Values(globalPrefix+realmKey)) > 1 {
		return false
	}
	actor.tenant, actor.realm = tenant, realm
	if member {
		actor.Member, err = GetRequiredMemberID(ctx)
		actor.Identity = md.Get(IdentityHeader)
		return err == nil && ValidUnitID(tenant) && len(md.Values(IdentityHeader)) <= 1
	}
	actor.Staff, err = GetRequiredStaffID(ctx)
	owners := md.Values(globalPrefix + staffTenantKey)
	actor.StaffTenant = tenant
	if len(owners) == 1 {
		actor.StaffTenant = owners[0]
	}
	return err == nil && len(owners) <= 1 && ValidUnitID(actor.StaffTenant) && (actor.Platform || actor.StaffTenant == tenant)
}

// ActorFromWorkload 重新比对当前作用域，避免派生上下文切换人员、渠道或租户后沿用上游主体。
func ActorFromWorkload(ctx context.Context) (WorkloadActor, bool) {
	if ctx != nil {
		if actor, ok := ctx.Value(actorKey{}).(WorkloadActor); ok {
			md, _ := metadata.FromServerContext(ctx)
			current := WorkloadActor{Platform: actor.Platform}
			if readActor(ctx, md, &current, actor.Member != "") && current == actor {
				return actor, true
			}
		}
	}
	return WorkloadActor{}, false
}
