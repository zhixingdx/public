// Package mixin switch
package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
)

// Title  mixin 通常用于表示 标题
type Title struct {
	mixin.Schema
	// CountBytes 用于公开写入协议按 UTF-8 字节计数的字段。
	CountBytes bool
}

// Fields _
func (m Title) Fields() []ent.Field {
	b := field.String("title")
	rule := "{max_len:511}"
	if m.CountBytes {
		b.MaxLen(511)
		rule = "{max_bytes:511}"
	} else {
		b.MaxRuneLen(511)
	}
	return []ent.Field{
		b.
			Comment("标题").
			Annotations(ann.Field{
				PbIndex:  219,
				Validate: rule,
				Query: ann.FieldQuery{
					Like:    true,
					NotLike: true,
				},
			}),
	}
}

// 副标题
type SubTitle struct {
	mixin.Schema
}

// Fields _
func (SubTitle) Fields() []ent.Field {
	return []ent.Field{
		field.String("subTitle").
			MaxRuneLen(511).
			Optional().
			Default("").
			Comment("副标题").
			Annotations(ann.Field{
				PbIndex:  222,
				Validate: "{max_len:511}",
				Query: ann.FieldQuery{
					Disabled: true,
				},
			}),
	}
}
