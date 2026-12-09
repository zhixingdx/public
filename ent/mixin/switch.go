// Package mixin switch
package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
)

// Switch  mixin 通常用于表示 停用/启用
type Switch struct {
	mixin.Schema
}

// Fields _
func (Switch) Fields() []ent.Field {
	return []ent.Field{
		field.Bool("switch").
			Default(false).
			Comment("开关").
			Annotations(ann.Field{
				PbIndex:     213,
				SwitchField: true,
			}),
	}
}

// PortalSwitch  mixin 通常用于表示 停用/启用
type PortalSwitch struct {
	mixin.Schema
}

// Fields _
func (PortalSwitch) Fields() []ent.Field {
	return []ent.Field{
		field.Bool("switch").
			Default(false).
			Comment("开关").
			Annotations(ann.Field{
				PbIndex:           213,
				SwitchPortalField: true,
			}),
	}
}
