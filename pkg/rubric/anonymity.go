package rubric

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// normalized 将待检查文本归一到可比较形式。
func normalized(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKC.String(s))
}

var identifying = regexp.MustCompile(`(?i)(我叫|本人姓名|我的名字|我的学校|我来自|我是.{0,30}(队长|同学|老师|学校|大学|学院|中学|小学|班级)|联系方式|身份证|学号|工号|手机号|真实姓名|署名|联系电话|微信号|mynameis|contactme|realname|fullname|idcard|memberid|staffid|phonenumber|email|^phone$|^mobile$|^姓名$|^作者$|^author$|^邮箱$|^电话$|^地址$|^address$|^uid$|^url$|^src$|^href$|1[3-9][0-9]{9}|[0-9]{17}[0-9x])`)

// Anonymous 只拦截可识别的显式身份线索，无法证明自由文本已匿名。
// 严格匿名的原始业务材料还需来源方独立确认可使用，不能据此自动授权。
func Anonymous(material map[string]any) bool {
	return len(material) > 0 && clean(material, 0)
}

// clean 递归检查提交内容并限制嵌套深度。
func clean(x any, depth int) bool {
	if depth > 16 {
		return false
	}
	switch v := x.(type) {
	case string:
		s := norm.NFKC.String(v)
		return utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\uFFFD@") && !strings.Contains(s, "://") && !identifying.MatchString(normalized(s))
	case map[string]any:
		for k, w := range v {
			if !clean(k, depth+1) || !clean(w, depth+1) {
				return false
			}
		}
	case []any:
		for _, w := range v {
			if !clean(w, depth+1) {
				return false
			}
		}
	case nil, bool, float64:
	default:
		return false
	}
	return true
}

// family 仅按匿名内容归并样本。指令、分值、字段名、引用和次序均不改变同源判定。
func family(v any) string {
	values := map[string]bool{}
	var collect func(any)
	collect = func(x any) {
		switch w := x.(type) {
		case map[string]any:
			for _, item := range w {
				collect(item)
			}
		case []any:
			for _, item := range w {
				collect(item)
			}
		case string:
			if s := normalized(w); s != "" {
				values[s] = true
			}
		case bool, float64:
			b, _ := json.Marshal(w)
			values[string(b)] = true
		}
	}
	collect(v)
	if len(values) == 0 {
		return ""
	}
	parts := make([]string, 0, len(values))
	for s := range values {
		parts = append(parts, s)
	}
	slices.Sort(parts)
	b, _ := json.Marshal(parts)
	return Digest(b)
}
