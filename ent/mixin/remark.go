// Package mixin mail
package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
)

// Remark mixin
type Remark struct {
	mixin.Schema
	// CountBytes 用于公开写入协议按 UTF-8 字节计数的字段。
	CountBytes bool
}

// Fields _
func (m Remark) Fields() []ent.Field {
	b := field.String("remark")
	rule := "{max_len:1023}"
	if m.CountBytes {
		b.MaxLen(1023)
		rule = "{max_bytes:1023}"
	} else {
		b.MaxRuneLen(1023)
	}
	return []ent.Field{
		b.
			Comment("备注").
			Optional().
			Default("").
			Annotations(
				ann.Field{
					PbIndex:  214,
					Validate: rule,
					Query: ann.FieldQuery{
						Like: true,
					},
					SearchType:           "text",
					NotPortalAdd:         true,
					NotPortalEdit:        true,
					NotPortalQuery:       true,
					NotPortalQueryReply:  true,
					NotPortalDetailReply: true,
				},
			),
	}
}
