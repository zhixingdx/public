// Package fieldrule 为 Ent JSON 字段和对应的公开写入协议定义相同的字符串边界。
package fieldrule

import (
	"fmt"
	"unicode/utf8"

	"entgo.io/ent"
	"github.com/zhixingdx/public/ent/ann"
)

// StringRule 定义集合单个值在 PB 和 Ent 中执行的同一规则。
type StringRule struct {
	Proto string
	Valid func(string) bool
}

func MaxBytes(n int) StringRule {
	return StringRule{fmt.Sprintf("{max_bytes:%d}", n), func(s string) bool { return len(s) <= n }}
}

func MaxRunes(n int) StringRule {
	return StringRule{fmt.Sprintf("{max_len:%d}", n), func(s string) bool { return utf8.RuneCountInString(s) <= n }}
}

// Items 给 []string 的每个元素添加写入校验，空集合沿用原字段的语义。
func Items(f ent.Field, cfg ann.Field, rule StringRule) ent.Field {
	cfg.Validate = "{items:{string:" + rule.Proto + "}}"
	d := f.Descriptor()
	d.Annotations = append(d.Annotations, cfg)
	d.Validators = append(d.Validators, func(values []string) error {
		for i, value := range values {
			if !rule.Valid(value) {
				return fmt.Errorf("%s[%d] 格式或长度无效", d.Name, i)
			}
		}
		return nil
	})
	return f
}

// Values 对 map[string]string 各语言的值执行与主字段相同的校验。
func Values(f ent.Field, cfg ann.Field, rule StringRule) ent.Field {
	cfg.Validate = "{values:{string:" + rule.Proto + "}}"
	d := f.Descriptor()
	d.Annotations = append(d.Annotations, cfg)
	d.Validators = append(d.Validators, func(values map[string]string) error {
		for lang, value := range values {
			if !rule.Valid(value) {
				return fmt.Errorf("%s[%q] 格式或长度无效", d.Name, lang)
			}
		}
		return nil
	})
	return f
}
