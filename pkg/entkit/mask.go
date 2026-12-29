package entkit

import (
	"slices"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// 仅接受显式的顶层可写字段。集合按掩码整体替换，标量须带值，显式声明可清空的字段除外，拒绝歧义更新。
func ValidPatch(req proto.Message, mask *fieldmaskpb.FieldMask, clearable ...string) bool {
	return validPatch(req, mask, clearable, false)
}

// ValidBizCallPatch 的定位字段由业务键唯一约束确定，不能同时作为待更新字段。
func ValidBizCallPatch(req proto.Message, mask *fieldmaskpb.FieldMask) bool {
	return validPatch(req, mask, nil, true)
}

func validPatch(req proto.Message, mask *fieldmaskpb.FieldMask, clearable []string, bizCall bool) bool {
	if req == nil || len(mask.GetPaths()) == 0 {
		return false
	}
	m := req.ProtoReflect()
	if !m.IsValid() {
		return false
	}
	fields := m.Descriptor().Fields()
	// 所见版本仅作并发控制条件。动态消息和生成的单条、批量请求逐项校验。
	if rev := fields.ByName("expected_revision"); rev != nil && (rev.IsList() || rev.Kind() != protoreflect.Int64Kind || m.Get(rev).Int() <= 0) {
		return false
	}
	fixed := func(name protoreflect.Name) bool {
		switch name {
		case "id", "tenant_id", "child_tenant_id", "expected_revision", "update_mask":
			return true
		case "service", "action", "biz_id":
			return bizCall
		}
		return false
	}
	selected := map[protoreflect.Name]bool{}
	for _, path := range mask.Paths {
		name := protoreflect.Name(path)
		f := fields.ByName(name)
		if f == nil || selected[name] || fixed(name) {
			return false
		}
		allowClear := f.HasPresence() && slices.Contains(clearable, path)
		if !f.IsList() && !f.IsMap() && !m.Has(f) && !allowClear {
			return false
		}
		selected[name] = true
	}
	valid := true
	m.Range(func(f protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		valid = fixed(f.Name()) || selected[f.Name()]
		return valid
	})
	return valid
}

// PatchClears 只在掩码选中且值缺省时清空。显式传 0、false 或空字符串均保留。
func PatchClears[T any](mask *fieldmaskpb.FieldMask, field string, value *T) bool {
	return value == nil && slices.Contains(mask.GetPaths(), field)
}

// PatchMap 仅替换掩码选中的字段。Protobuf 无法区分空集合与未提供集合，选中时 nil 表示清空。
func PatchMap[K comparable, V any](mask *fieldmaskpb.FieldMask, field string, value map[K]V) (map[K]V, bool) {
	if !slices.Contains(mask.GetPaths(), field) {
		return nil, false
	}
	if value == nil {
		value = map[K]V{}
	}
	return value, true
}

// PatchList 与 PatchMap 使用相同的整体替换规则，保留输入顺序。
func PatchList[T any](mask *fieldmaskpb.FieldMask, field string, value []T) ([]T, bool) {
	if !slices.Contains(mask.GetPaths(), field) {
		return nil, false
	}
	if value == nil {
		value = []T{}
	}
	return value, true
}
