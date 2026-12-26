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

const i18nKeyProtoRule = `{min_len:1,max_len:35,pattern:"^[A-Za-z0-9_-]+$"}`

// I18NMapKeyProtoValidate 返回多语言 map<string, *> 字段在 Proto 中通用的键格式约束。
func I18NMapKeyProtoValidate() string {
	return "{keys:{string:" + i18nKeyProtoRule + "}}"
}

// ValidLangKey 校验多语言字典键是否合法（1..35 位 ASCII 字母、数字、连字符或下划线，且不为通配符 *）。
func ValidLangKey(key string) bool {
	if len(key) == 0 || len(key) > 35 || key == "*" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// Values 对 map[string]string 各语言的键与值同时执行边界校验。
func Values(f ent.Field, cfg ann.Field, rule StringRule) ent.Field {
	cfg.Validate = "{keys:{string:" + i18nKeyProtoRule + "},values:{string:" + rule.Proto + "}}"
	d := f.Descriptor()
	d.Annotations = append(d.Annotations, cfg)
	d.Validators = append(d.Validators, func(values map[string]string) error {
		for lang, value := range values {
			if !ValidLangKey(lang) || !rule.Valid(value) {
				return fmt.Errorf("%s[%q] 格式或长度无效", d.Name, lang)
			}
		}
		return nil
	})
	return f
}
