package preference

import (
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// validTable 校验版本、列和预设的完整结构，不能因一项无效而放宽原有筛选条件。
func validTable(name string, obj map[string]any) bool {
	if !fieldsOnly(obj, "schemaVersion", "columns", "pinnedFilterKeys", "density", "savedPresets", "defaultPresetId") ||
		obj["schemaVersion"] != "pivot.table-pref/v1" || !optionalEnum(obj, "density", "small", "middle", "large") {
		return false
	}
	if pinned, exists := obj["pinnedFilterKeys"]; exists && !stringList(pinned, 128, validField) {
		return false
	}
	cols, ok := obj["columns"].([]any)
	if !ok || len(cols) > 128 {
		return false
	}
	seen := make(map[string]bool, len(cols))
	for _, item := range cols {
		column, ok := item.(map[string]any)
		if !ok || !fieldsOnly(column, "key", "visible", "fixed", "width") || !optionalEnum(column, "fixed", "left", "right") {
			return false
		}
		key, keyOK := column["key"].(string)
		if _, boolOK := column["visible"].(bool); !boolOK || !keyOK || !validField(key) || seen[key] {
			return false
		}
		seen[key] = true
		if width, exists := column["width"]; exists {
			n, ok := width.(float64)
			if !ok || n != math.Trunc(n) || n < 1 || n > 4096 {
				return false
			}
		}
	}
	return validPresets(name, obj)
}

// validPresets 每张表最多二十个预设，默认指针必须指向本对象中唯一的预设标识。
func validPresets(name string, obj map[string]any) bool {
	entries, exists := obj["savedPresets"]
	items, ok := entries.([]any)
	if exists && (!ok || len(items) > 20) {
		return false
	}
	ids := make(map[string]bool, len(items))
	names := make(map[string]bool, len(items))
	for _, item := range items {
		preset, ok := item.(map[string]any)
		if !ok || !fieldsOnly(preset, "id", "name", "filters") {
			return false
		}
		id, _ := preset["id"].(string)
		label, _ := preset["name"].(string)
		if !identifier.MatchString(id) || id == "constructor" || id == "prototype" || ids[id] || names[label] ||
			label == "" || label != strings.TrimSpace(label) || utf8.RuneCountInString(label) > 48 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
			return false
		}
		ids[id], names[label] = true, true
		filters, ok := preset["filters"].(map[string]any)
		if !ok || !validFilters(name, filters) {
			return false
		}
	}
	if value, exists := obj["defaultPresetId"]; exists {
		id, ok := value.(string)
		return ok && ids[id]
	}
	return true
}

// 仅这三张表可在布局之外保存筛选值，匹配完整键以免子表继承。
const (
	units         = "governance.access.units"
	realms        = "governance.config.realms"
	subscriptions = "governance.organization.subscriptions"
)

// validFilters 只允许已登记的非敏感业务值，禁止自由搜索、联系人及租户选择参数。
func validFilters(name string, filters map[string]any) bool {
	if len(filters) == 0 {
		return false
	}
	switch name {
	case realms, units:
		for key, value := range filters {
			if key != "switch" && (name != units || key != "discoverable") {
				return false
			}
			if _, ok := value.(bool); !ok {
				return false
			}
		}
	case subscriptions:
		if !fieldsOnly(filters, "state", "expiringDays") ||
			!optionalEnum(filters, "state", "ACTIVE", "NOT_STARTED", "EXPIRED", "TERMINATED", "EXEMPT", "REQUIRED") {
			return false
		}
		if value, exists := filters["expiringDays"]; exists {
			days, ok := value.(string)
			n, err := strconv.ParseUint(days, 10, 16)
			return ok && err == nil && n <= 36500
		}
	default:
		return false
	}
	return true
}
