package mixin

import (
	"fmt"
	"regexp"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
	"github.com/zhixingdx/public/pkg/utils"
)

// StaffOrMemberRef 按业务角色保存不可变的账号引用。匿名记录的三个字段均为空。
type StaffOrMemberRef struct {
	mixin.Schema
	Role     string
	Optional bool
}

// Annotations 将匿名与完整引用的互斥条件同时落实到数据库，覆盖直接使用 Ent 的写入。
func (m StaffOrMemberRef) Annotations() []schema.Annotation {
	tenant, kind, id := utils.ToSnake(m.Role+"TenantID"), utils.ToSnake(m.Role+"Type"), utils.ToSnake(m.Role+"ID")
	complete := fmt.Sprintf("(%s IS NOT NULL AND %s <> '' AND %s IS NOT NULL AND %s IN ('staff','member') AND %s IS NOT NULL AND %s <> '')", tenant, tenant, kind, kind, id, id)
	if m.Optional {
		complete += fmt.Sprintf(" OR (%s IS NULL AND %s IS NULL AND %s IS NULL)", tenant, kind, id)
	}
	return []schema.Annotation{entsql.Check(complete)}
}

// Fields 定义角色的账号租户、类型和 ID。
func (m StaffOrMemberRef) Fields() []ent.Field {
	column := func(suffix, label string, size, number int, kind string) ent.Field {
		f := field.String(m.Role + suffix).Immutable().MaxLen(size).NotEmpty().Comment(label)
		if m.Optional {
			f.Optional()
		}
		if suffix == "Type" {
			f.Match(staffOrMemberType)
		}
		return f.Annotations(ann.Field{PbIndex: number, AutoCreate: true, MyOwnerKind: kind,
			NotPortalAdd: true, NotPortalEdit: true, NotPortalQuery: true, NotPortalDetailReply: true, NotPortalQueryReply: true})
	}
	return []ent.Field{
		column("TenantID", "账号所属租户", 63, 254, ""),
		column("Type", "账号类型", 6, 255, ""),
		column("ID", "账号 ID", 15, 256, "staffOrMember"),
	}
}

var staffOrMemberType = regexp.MustCompile("^(staff|member)$")
