package preference

import (
	"encoding/json"
	"math"
	"slices"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	shellBytes = 16 << 10
	tableBytes = 32 << 10
	maxDepth   = 8
	maxNodes   = 2048
)

// SameValue 比较同一版本的数据内容，避免 JSON 键序、空白或数据库规范化导致空写。
// 版本冲突必须先由仓储裁决，不能以值相同绕过预期修订校验。
func (r Record) SameValue(other Record) bool {
	if r.Reset != other.Reset || r.SchemaVersion != other.SchemaVersion {
		return false
	}
	if r.Reset {
		return true
	}
	a, b := decodePayload(r.Payload), decodePayload(other.Payload)
	return a != nil && b != nil && proto.Equal(a, b)
}

// decodePayload 限制回读递归深度；未知、损坏或超限的数据不能作为默认设置下发。
func decodePayload(data []byte) *structpb.Struct {
	// MySQL JSON 返回文本时可能增加空格，规范化后再按对象实际字节数校验。
	if len(data) == 0 || len(data) > tableBytes*2 {
		return nil
	}
	payload := &structpb.Struct{}
	if err := (protojson.UnmarshalOptions{RecursionLimit: maxDepth + 2}).Unmarshal(data, payload); err != nil {
		return nil
	}
	return payload
}

// pack 仅接收类型声明的字段和值。稳定序列化后按字节而非字符数限制入库和响应。
func pack(owner Owner, k Key, payload *structpb.Struct) ([]byte, error) {
	nodes := maxNodes
	if payload == nil || !bounded(structpb.NewStructValue(payload), 1, &nodes) {
		return nil, ErrInvalid
	}
	obj := payload.AsMap()
	limit := shellBytes
	var ok bool
	switch k.Kind {
	case "ui":
		ok = validUI(obj)
	case "workspace":
		ok = validWorkspace(obj)
	case "table":
		limit = tableBytes
		// 只有平台目录已登记可持久化的筛选值，租户不能借用同名表的规则。
		name := k.PreferenceKey
		if owner.Directory != "platform" {
			name = ""
		}
		ok = validTable(name, obj)
	}
	if !ok {
		return nil, ErrInvalid
	}
	data, err := json.Marshal(obj)
	if err != nil || len(data) > limit {
		return nil, ErrInvalid
	}
	return data, nil
}

// bounded 在将 Struct 展开成 Go 对象前限制深度、节点和文本，拒绝无值、非有限数与原型键。
func bounded(value *structpb.Value, depth int, nodes *int) bool {
	if value == nil || depth > maxDepth || *nodes <= 0 {
		return false
	}
	*nodes--
	switch v := value.Kind.(type) {
	case *structpb.Value_StructValue:
		if v.StructValue == nil {
			return false
		}
		for name, child := range v.StructValue.Fields {
			if !validField(name) || !bounded(child, depth+1, nodes) {
				return false
			}
		}
	case *structpb.Value_ListValue:
		if v.ListValue == nil {
			return false
		}
		for _, child := range v.ListValue.Values {
			if !bounded(child, depth+1, nodes) {
				return false
			}
		}
	case *structpb.Value_StringValue:
		return len(v.StringValue) <= 512 && utf8.ValidString(v.StringValue)
	case *structpb.Value_NumberValue:
		return !math.IsNaN(v.NumberValue) && !math.IsInf(v.NumberValue, 0)
	case *structpb.Value_BoolValue:
		return true
	default:
		return false
	}
	return true
}

// validField 只允许稳定的字段标识，拒绝客户端对象原型相关键。
func validField(name string) bool {
	return fieldName.MatchString(name) && name != "constructor" && name != "prototype"
}

// fieldsOnly 按对象逐层拒绝未声明字段。必需字段由各类型继续校验。
func fieldsOnly(obj map[string]any, names ...string) bool {
	for name := range obj {
		if !slices.Contains(names, name) {
			return false
		}
	}
	return true
}

// optionalEnum 允许字段缺省，提交时必须是已登记的字符串枚举。
func optionalEnum(obj map[string]any, name string, allowed ...string) bool {
	value, exists := obj[name]
	if !exists {
		return true
	}
	text, ok := value.(string)
	return ok && slices.Contains(allowed, text)
}

// validUI 仅同步用户主动选择的语言和主题，清空对象必须使用重置命令。
func validUI(obj map[string]any) bool {
	return len(obj) > 0 && fieldsOnly(obj, "language", "theme") &&
		optionalEnum(obj, "language", "zh-CN", "en-US", "zh-TW", "ru-RU") &&
		optionalEnum(obj, "theme", "auto", "dark", "light")
}

// stringList 保留顺序和显式空列表，拒绝重复项、非法类型和静默截断。
func stringList(value any, limit int, accept func(string) bool) bool {
	entries, ok := value.([]any)
	if !ok || len(entries) > limit {
		return false
	}
	seen := make(map[string]bool, len(entries))
	for _, item := range entries {
		key, ok := item.(string)
		if !ok || seen[key] || !accept(key) {
			return false
		}
		seen[key] = true
	}
	return true
}

// validWorkspace 快捷入口仅保存站内纯路径。客户端显示前必须与当前授权菜单求交。
func validWorkspace(obj map[string]any) bool {
	for name, value := range obj {
		switch name {
		case "density":
			if !optionalEnum(obj, "density", "relaxed", "normal", "compact") {
				return false
			}
		case "siderCollapsed":
			if _, ok := value.(bool); !ok {
				return false
			}
		case "shortcuts":
			if !stringList(value, 8, func(path string) bool { return len(path) <= 256 && localPath.MatchString(path) }) {
				return false
			}
		default:
			return false
		}
	}
	return len(obj) > 0
}
