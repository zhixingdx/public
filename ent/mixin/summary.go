// Package mixin switch
package mixin

import (
	"fmt"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
)

// Summary  mixin 通常用于表示 简介	存放 html 之类的文本信息
type Summary struct {
	mixin.Schema
	// MaxBytes 大于零时约束摘要的写入字节数。
	MaxBytes int
}

// Fields _
func (m Summary) Fields() []ent.Field {
	b := field.Text("summary")
	var rule string
	if m.MaxBytes > 0 {
		rule = fmt.Sprintf("{max_bytes:%d}", m.MaxBytes)
		b.Validate(func(v string) error {
			if len(v) > m.MaxBytes {
				return fmt.Errorf("摘要超过 %d 字节", m.MaxBytes)
			}
			return nil
		})
	}
	return []ent.Field{
		b.Optional().
			Default("").
			Comment("简介").
			Annotations(ann.Field{
				PbIndex:    217,
				Validate:   rule,
				S3Presign:  true,
				XSSFilter:  true,
				SearchType: "text",
				Query: ann.FieldQuery{
					Disabled: true,
				},
			}),
	}
}
