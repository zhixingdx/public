// Package interaction 提供共享资源本人操作使用的账号边界、批量结果及统计刷新。
package interaction

import (
	"context"
	"slices"

	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/memberauth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// Selection 分别绑定资源租户和会话账号。Code 为空只用于目录或合并状态读取。
type Selection struct {
	Actor    identity.StaffOrMemberRef
	TenantID string
	Code     string
}

// FromSession 仅接受当前端的已认证账号。资源租户参数只由允许跨单位的员工方法传入。
func FromSession(ctx context.Context, l *lang.CommonLang, portal bool, target, code string) (Selection, error) {
	tenant, err := meta.GetTenantID(ctx)
	if err != nil || !identity.ValidID(tenant) {
		return Selection{}, fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
	}
	actor := identity.StaffOrMemberRef{TenantID: tenant}
	if portal {
		actor.Type = "member"
		actor.ID, err = memberauth.GetID(ctx, l)
	} else {
		actor.Type = "staff"
		actor.ID, err = auth.GetID(ctx, l)
	}
	if err != nil {
		return Selection{}, err
	}
	if !identity.ValidID(actor.ID) || len(actor.ID) > 15 || (!portal && auth.StaffTenantID(ctx) != tenant) || portal && target != "" {
		return Selection{}, fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
	}
	if target == "" {
		target = tenant
	}
	if !meta.ValidTenantID(target) {
		return Selection{}, fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
	}
	return Selection{Actor: actor, TenantID: target, Code: code}, nil
}

// State 只返回有权查看的目标，不包含归属信息或关系行 ID。
type State struct {
	ID    string
	Codes []string
}

func (s State) Active(code string) *bool {
	active := slices.Contains(s.Codes, code)
	return &active
}

// Change 由生成的、已授权的方法构造，客户端不能提供 Slot。
type Change struct {
	Selection
	Slot   string
	Enable bool
}
