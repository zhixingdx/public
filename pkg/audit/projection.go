package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	pb "github.com/zhixingdx/public/api/base/audit/v1"
	"github.com/zhixingdx/public/pkg/audit/rule"
	"github.com/zhixingdx/public/pkg/versionedresource"
)

// ErrProjection 表示源值不能安全、完整地编码，仅供内部诊断及边界本地化。
var ErrProjection = errors.New("invalid audit projection")

// Field 与生成器共享相同的存储列投影。
type Field = rule.Field

// Values 用字段存在性保存 SQL NULL；JSON null 仍以原始 null 文本存在。
type Values map[string]json.RawMessage

// ValueText 读取事件身份列的无损文本，字符串去引号而整数保持十进制。
func ValueText(value json.RawMessage) string {
	var text string
	if json.Unmarshal(value, &text) == nil {
		return text
	}
	return string(value)
}

// CredentialName 为已分类凭据提供额外名称兜底，不能用于推断普通字段已加密。
func CredentialName(name string) bool {
	return rule.CredentialName(name)
}

// Pointer 把 Schema 字段名编码为单个 RFC6901 路径段。
func Pointer(name string) string {
	return "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
}

// CanonicalValue 在源端拒绝重复键、凭据子树及深度越界，并无损规范化数字。
func CanonicalValue(raw []byte) (json.RawMessage, error) {
	return canonicalValue(raw, rule.BodyBytes)
}

func canonicalValue(raw []byte, limit int) (json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > limit || !utf8.Valid(raw) {
		return nil, ErrProjection
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := checkJSONValue(decoder, 0); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrProjection
	}
	value, err := versionedresource.CanonicalJSON(json.RawMessage(raw))
	if err != nil || len(value) > limit {
		return nil, ErrProjection
	}
	return value, nil
}

// checkJSONValue 在解码覆盖重复键之前检查结构和动态凭据。
func checkJSONValue(decoder *json.Decoder, depth int) error {
	token, err := decoder.Token()
	if err != nil {
		return ErrProjection
	}
	delim, compound := token.(json.Delim)
	if !compound {
		return nil
	}
	if depth >= 16 {
		return ErrProjection
	}
	seen := map[string]bool{}
	for decoder.More() {
		if delim == '{' {
			key, err := decoder.Token()
			if err != nil {
				return ErrProjection
			}
			name, ok := key.(string)
			if !ok || seen[name] || CredentialName(name) {
				return ErrProjection
			}
			seen[name] = true
		}
		if err := checkJSONValue(decoder, depth+1); err != nil {
			return err
		}
	}
	end, err := decoder.Token()
	if err != nil || (delim == '{' && end != json.Delim('}')) || (delim == '[' && end != json.Delim(']')) {
		return ErrProjection
	}
	return nil
}

// SQLValue 直接编码驱动返回的原值；nil 单独交由调用者表示 SQL NULL。
func SQLValue(kind string, value any) (json.RawMessage, error) {
	if value == nil {
		return nil, nil
	}
	if kind == "json" {
		switch raw := value.(type) {
		case []byte:
			return canonicalValue(raw, rule.ArchiveBytes)
		case string:
			return canonicalValue([]byte(raw), rule.ArchiveBytes)
		default:
			return nil, ErrProjection
		}
	}
	if raw, ok := value.([]byte); ok {
		value = string(raw)
	}
	if kind == "number" {
		return CanonicalValue([]byte(fmt.Sprint(value)))
	}
	if kind == "bool" {
		switch fmt.Sprint(value) {
		case "1", "true":
			return json.RawMessage("true"), nil
		case "0", "false":
			return json.RawMessage("false"), nil
		default:
			return nil, ErrProjection
		}
	}
	if instant, ok := value.(time.Time); ok {
		value = instant.UTC()
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, ErrProjection
	}
	return canonicalValue(raw, rule.ArchiveBytes)
}

// EntityValue 编码 Ent 新建实体字段；JSON 直接使用实体值，避免批量创建后逐行回读数据库。
func EntityValue(kind string, value any) (json.RawMessage, error) {
	if value == nil {
		return nil, nil
	}
	reflected := reflect.ValueOf(value)
	for reflected.Kind() == reflect.Interface || reflected.Kind() == reflect.Pointer {
		if reflected.IsNil() {
			return nil, nil
		}
		reflected = reflected.Elem()
	}
	value = reflected.Interface()
	if kind != "json" {
		return SQLValue(kind, value)
	}
	var raw []byte
	switch typed := value.(type) {
	case json.RawMessage:
		raw = typed
	case []byte:
		raw = typed
	case string:
		raw = []byte(typed)
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, ErrProjection
		}
		raw = encoded
	}
	// 此处冻结存储值。普通事件的正文预算在组装变更集后单独校验。
	return SQLValue(kind, raw)
}

// Snapshot 冻结完整应采字段，不用省略字段掩盖编码失败。
func Snapshot(values Values) (string, error) {
	raw, err := json.Marshal(values)
	if err != nil {
		return "", ErrProjection
	}
	canonical, err := canonicalValue(raw, rule.ArchiveBytes)
	return string(canonical), err
}

// Changes 按真实存储前后值计算差异，自动更新时间不能独自产生业务事件。
func Changes(fields []Field, before, after Values) ([]*pb.Change, error) {
	changes := []*pb.Change{}
	business := false
	valueBytes := 0
	for _, field := range fields {
		old, oldPresent := before[field.Name]
		next, nextPresent := after[field.Name]
		if oldPresent == nextPresent && bytes.Equal(old, next) {
			continue
		}
		valueBytes += len(old) + len(next)
		if valueBytes > rule.BodyBytes || len(changes) == rule.MaxChanges {
			return nil, ErrProjection
		}
		change := &pb.Change{Path: Pointer(field.Name), BeforePresent: oldPresent, AfterPresent: nextPresent}
		if oldPresent {
			text := string(old)
			change.Before = &text
		}
		if nextPresent {
			text := string(next)
			change.After = &text
		}
		changes = append(changes, change)
		business = business || !field.System
	}
	if !business {
		return nil, nil
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	if err := checkChangeBody(changes); err != nil {
		return nil, err
	}
	return changes, nil
}

// checkChangeBody 用中央正文编码计量，避免把原始 JSON 当作 PB 字符串重复转义。
// 调用方已限制变更值的总字节数或整个 PB 信封。规范化只操作副本，不改变重试内容。
func checkChangeBody(changes []*pb.Change) error {
	if len(changes) == 0 {
		return nil
	}
	if len(changes) > rule.MaxChanges {
		return ErrProjection
	}
	body := make([]rule.Change, len(changes))
	for i, c := range changes {
		if c == nil {
			return ErrProjection
		}
		v := rule.Change{Path: c.Path, BeforePresent: c.BeforePresent, Before: c.Before, AfterPresent: c.AfterPresent, After: c.After}
		if !v.ValidPresence() {
			return ErrProjection
		}
		for _, ptr := range []**string{&v.Before, &v.After} {
			if *ptr == nil {
				continue
			}
			raw, err := CanonicalValue([]byte(**ptr))
			if err != nil {
				return err
			}
			text := string(raw)
			*ptr = &text
		}
		body[i] = v
	}
	raw, err := json.Marshal(body)
	if err != nil || len(raw) > rule.BodyBytes {
		return ErrProjection
	}
	return nil
}
