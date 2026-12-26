package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
)

// ResourceInteraction 保存目标、操作编码和互斥位置。位置只由生成仓储确定。
type ResourceInteraction struct {
	mixin.Schema
	TargetField string
}

func (m ResourceInteraction) Fields() []ent.Field {
	return []ent.Field{
		field.String(m.TargetField).NotEmpty().Immutable().MaxLen(15).Comment("稳定资源 ID").Annotations(ann.Field{PbIndex: 2}),
		field.String("slot").NotEmpty().Immutable().MaxLen(38).Comment("操作唯一位置").Annotations(ann.Field{PbIndex: 3}),
		field.String("code").NotEmpty().Immutable().MaxLen(32).Comment("当前操作").Annotations(ann.Field{PbIndex: 4}),
	}
}

func (m ResourceInteraction) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenantID", m.TargetField, "actorTenantID", "actorType", "actorID", "slot").Unique(),
		index.Fields("actorTenantID", "actorType", "actorID", "code", "createTime", "id"),
		index.Fields("tenantID", m.TargetField, "code"),
	}
}
