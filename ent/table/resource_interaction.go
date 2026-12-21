package table

import (
	"reflect"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"github.com/zhixingdx/public/ent/ann"
	"github.com/zhixingdx/public/ent/mixin"
	"github.com/zhixingdx/public/pkg/utils"
)

// ResourceInteraction 提供稳定资源 T 的专属互动表。业务表只需嵌入本类型。
type ResourceInteraction[T ent.Interface] struct{ ent.Schema }

func (ResourceInteraction[T]) storage() ann.ResourceInteractionStorage {
	name := reflect.TypeFor[T]().Name()
	return ann.ResourceInteractionStorage{Target: name, Field: utils.FirstLower(name) + "ID"}
}

func (t ResourceInteraction[T]) Annotations() []schema.Annotation {
	// 目标主键和引用列必须使用相同字符集与排序规则。未显式指定时两表同时继承服务迁移选项。
	var owner T
	var sql entsql.Annotation
	for _, a := range owner.Annotations() {
		switch cfg := a.(type) {
		case entsql.Annotation:
			sql.Charset, sql.Collation = cfg.Charset, cfg.Collation
		case *entsql.Annotation:
			sql.Charset, sql.Collation = cfg.Charset, cfg.Collation
		}
	}
	return []schema.Annotation{
		ann.Table{TableName: t.storage().Target + "互动关系", DisableManageAutoService: true},
		sql,
		t.storage(),
	}
}

func (t ResourceInteraction[T]) Mixin() []ent.Mixin {
	return []ent.Mixin{mixin.SonyflakeID{}, mixin.CreateTime{}, mixin.TenantID{}, mixin.StaffOrMemberRef{Role: "actor"}, mixin.ResourceInteraction{TargetField: t.storage().Field}}
}

func (t ResourceInteraction[T]) Edges() []ent.Edge {
	return []ent.Edge{edge.To("target", T.Type).Field(t.storage().Field).Required().Unique().Immutable().Annotations(ann.Edge{PbIndex: 21})}
}
