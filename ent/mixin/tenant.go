// Package mixin appid
package mixin

import (
	"regexp"
	"strconv"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
	"github.com/zhixingdx/public/ent/fieldrule"
	"github.com/zhixingdx/public/pkg/dict"
)

// TenantID mixin 通常用于 sass 场景中标识不同的 租户
type TenantID struct {
	mixin.Schema
	Collation string
	// OpaqueKey 允许业务仓储按原始 UTF-8 字节区分租户键。
	OpaqueKey bool
}

// Fields 定义由生成器参与租户隔离的不可变归属字段。
func (m TenantID) Fields() []ent.Field {
	return []ent.Field{tenantField(m.Collation, m.OpaqueKey, false)}
}

func tenantField(collation string, opaqueKey, onlyPortal bool) ent.Field {
	f := field.String("tenantID").MaxLen(63).Comment("租户 ID").Immutable()
	rule := tenantIDPB
	if opaqueKey {
		f.NotEmpty()
		rule = "{min_bytes:1,max_bytes:63}"
	} else {
		f.Match(tenantIDRegexp)
	}
	f.Annotations(ann.Field{PbIndex: 205, SassField: true, SassOnlyPortal: onlyPortal, Validate: rule})
	if collation != "" {
		f.Annotations(entsql.Annotation{Collation: collation})
	}
	return f
}

// Indexes 为租户归属查询声明索引。
func (TenantID) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenantID"),
	}
}

// TenantIDPattern 与租户 metadata 相同，允许可打印 ASCII 及内部空格。
const TenantIDPattern = "^[!-~]([ -~]*[!-~])?$"

var (
	tenantIDRegexp = regexp.MustCompile(TenantIDPattern)
	tenantIDPB     = "{min_bytes:1,max_bytes:63,pattern:" + strconv.Quote(TenantIDPattern) + "}"
)

// TenantIDOnlyPortal mixin 通常用于 sass 场景中标识不同的 租户
type TenantIDOnlyPortal struct {
	mixin.Schema
	Collation string
	// OpaqueKey 允许业务仓储按原始 UTF-8 字节区分租户键。
	OpaqueKey bool
}

// Fields 定义仅在 Portal 侧自动参与租户隔离的不可变归属字段。
func (m TenantIDOnlyPortal) Fields() []ent.Field {
	return []ent.Field{tenantField(m.Collation, m.OpaqueKey, true)}
}

// Indexes 为门户租户归属查询声明索引。
func (TenantIDOnlyPortal) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenantID"),
	}
}

// StaffSVisibilityScope 定义员工消费范围（none 关闭）；个人范围须显式启用且配合唯一 MyOwner 字段。
type StaffSVisibilityScope struct {
	mixin.Schema
	AllowSelf bool
	// TenantOnly 将参与限制在所属租户，范围仅有 none 和 internal。
	TenantOnly bool
}

// Fields 定义租户可见范围、可见租户与不可变 Realm 字段。
func (m StaffSVisibilityScope) Fields() []ent.Field {
	if m.TenantOnly {
		return []ent.Field{field.Enum("visibilityScope").Values("none", "internal").Optional().Default("none").Comment("本租户员工参与范围").Annotations(ann.Field{PbIndex: 231, Validate: `{in:["none","internal"]}`})}
	}
	scope := field.Enum("visibilityScope").Comment("租户可见范围").Optional().GoType(dict.StaffSVisibilityScopeInternal).Default(dict.StaffSVisibilityScopeInternal.String()).Annotations(ann.Field{PbIndex: 231, Query: ann.FieldQuery{In: true, NotIn: true}})
	if m.AllowSelf {
		// 仅为具备本人鉴权的表增加 self。
		scope.Values(dict.StaffSVisibilityScopeSelf.String())
	}
	return []ent.Field{
		scope,
		stringList("visibleTenants", "可见租户", fieldrule.StringRule{Proto: tenantIDPB, Valid: func(s string) bool { return len(s) <= 63 && tenantIDRegexp.MatchString(s) }}, ann.Field{PbIndex: 232, IndexJSONArrItemLen: 63}),
		field.String("realm").
			MinLen(2).
			MaxLen(31).
			Default("default").
			Immutable().
			Comment("所属业务渠道").
			Annotations(ann.Field{
				PbIndex:    244,
				OnlyData:   true,
				AutoCreate: true,
				DefaultFn: &ann.FieldFunc{
					PkgPath: []string{"github.com/zhixingdx/public/pkg/middleware/meta"},
					Place:   ann.PlaceData,
					GetStr: `currentRealm, realmErr := meta.GetRealm(ctx)
if realmErr != nil { return nil, realmErr }`,
					SetStr: `db.SetRealm(currentRealm)`,
				},
			}),
	}
}

// Indexes 为 Realm 与可见范围组合查询提供 Ent 可识别的索引。
func (m StaffSVisibilityScope) Indexes() []ent.Index {
	if m.TenantOnly {
		return nil
	}
	return []ent.Index{
		index.Fields("realm", "visibilityScope"),
	}
}

// PlatformVisibilityScope 为平台维护的无租户归属资源提供四档范围，沿用既有 Realm 写入规则和索引。
type PlatformVisibilityScope struct{ StaffSVisibilityScope }

func (v PlatformVisibilityScope) Fields() []ent.Field {
	fields := v.StaffSVisibilityScope.Fields()
	fields[0] = PlatformVisibilityField(ann.Field{PbIndex: 231, Query: ann.FieldQuery{In: true, NotIn: true}})
	return fields
}

// PlatformVisibilityField 提供平台专属四档枚举，调用方按资源的治理动作设置写入注解。
func PlatformVisibilityField(annotation ann.Field) ent.Field {
	scope := field.Enum("visibilityScope").GoType(dict.StaffSVisibilityScopeInternal).
		Optional().Default("internal").Comment("平台、指定租户、全部已登录租户或公开").
		Annotations(annotation)
	// GoType 会注册员工侧全部枚举。平台可见性使用独立的四档集合。
	scope.Descriptor().Enums = nil
	return scope.Values(dict.StaffSVisibilityScopeInternal.String(), dict.StaffSVisibilityScopeCross.String(),
		dict.StaffSVisibilityScopePublic.String(), dict.StaffSVisibilityScopeTenants.String())
}
