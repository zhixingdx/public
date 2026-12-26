// Package thirdlogin 处理第三方登录的授权与身份资料。账号归属、准入和会话由调用服务决定。
package thirdlogin

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"
)

// Field 从资料中读取字段。普通名称直接查键，嵌套字段用 JSON Pointer，
// 例如 /attributes/school/code。对象、数组、null 和不精确的数值不能作为标识。
// 第二个返回值表示键是否存在，便于实名资料覆盖基础资料时区分显式清空和缺失。
func Field(doc any, path string) (string, bool) {
	if path == "" {
		return "", false
	}
	parts := []string{path}
	if strings.HasPrefix(path, "/") {
		parts = strings.Split(path[1:], "/")
		if len(parts) > 16 {
			return "", false
		}
		for i, part := range parts {
			if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(part, "~1", ""), "~0", ""), "~") {
				return "", false
			}
			parts[i] = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		}
	}
	for _, key := range parts {
		var found bool
		switch obj := doc.(type) {
		case *structpb.Struct:
			v, ok := obj.GetFields()[key]
			found = ok
			if child := v.GetStructValue(); child != nil {
				doc = child
			} else {
				doc = v.AsInterface()
			}
		case map[string]any:
			doc, found = obj[key]
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(obj) || strconv.Itoa(i) != key {
				return "", false
			}
			doc, found = obj[i], true
		}
		if !found {
			return "", false
		}
	}
	switch v := doc.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) >= 1<<53 {
			return "", true
		}
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", true
}

// MappedField 按实名扩展优先、基础资料其次的顺序处理多份资料。
// 显式映射和各提供方的候选名在同一份资料里按顺序查找。
func MappedField(sources []*structpb.Struct, mapped string, defaults ...string) string {
	keys := append([]string{strings.TrimSpace(mapped)}, defaults...)
	for i := len(sources) - 1; i >= 0; i-- {
		present := false
		for _, key := range keys {
			value, ok := Field(sources[i], key)
			if ok {
				present = true
			}
			if value != "" {
				return value
			}
		}
		if present {
			break
		}
	}
	return ""
}
