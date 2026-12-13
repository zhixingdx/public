// Package dict 租户相关字典
/* cSpell:disable */
package dict

import (
	"github.com/zhixingdx/public/pkg/lang"
)

// StaffSVisibilityScope 租户可见范围
// 用于控制资源在不同租户之间的可见性
type StaffSVisibilityScope string

const (
	// StaffSVisibilityScopeNone 仅在员工消费范围中启用，表示关闭员工消费。
	StaffSVisibilityScopeNone StaffSVisibilityScope = "none"
	// StaffSVisibilityScopeTenants 仅用于平台资源，表示同 Realm 的已认证租户。
	StaffSVisibilityScopeTenants StaffSVisibilityScope = "tenants"
	// StaffSVisibilityScopeSelf 个人可见（仅所属租户内的本人可见，Schema 须显式启用）。
	StaffSVisibilityScopeSelf StaffSVisibilityScope = "self"
	// StaffSVisibilityScopeInternal 内部可见（仅本租户可见）
	StaffSVisibilityScopeInternal StaffSVisibilityScope = "internal"
	// StaffSVisibilityScopeCross 跨租户可见（指定租户可见）
	StaffSVisibilityScopeCross StaffSVisibilityScope = "cross"
	// StaffSVisibilityScopePublic 公开可见（所有租户可见）
	StaffSVisibilityScopePublic StaffSVisibilityScope = "public"
)

// StaffSVisibilityScopeValues 返回默认范围，个人范围由具备本人鉴权的 Schema 显式追加。
func StaffSVisibilityScopeValues() []string {
	return []string{
		string(StaffSVisibilityScopeInternal),
		string(StaffSVisibilityScopeCross),
		string(StaffSVisibilityScopePublic),
		string(StaffSVisibilityScopeNone),
	}
}

// StaffSVisibilityScopeLabels 租户可见范围标签
func StaffSVisibilityScopeLabels() map[string]string {
	return map[string]string{
		"none":     "none",
		"self":     "self",
		"internal": "internal",
		"cross":    "cross",
		"public":   "public",
	}
}

// 多语言支持
var staffSVisibilityScopeLangMap = map[string]map[string]string{
	"zh": {
		"none":     "员工不可见",
		"self":     "仅本人可见",
		"internal": "内部可见",
		"cross":    "跨单位可见",
		"public":   "公开可见",
	},
	"en": {
		"none":     "Hidden from staff",
		"self":     "Self Only",
		"internal": "Internal Only",
		"cross":    "Cross Organization",
		"public":   "Public",
	},
	"ru": {
		"none":     "скрыто от сотрудников",
		"self":     "только для себя",
		"internal": "внутренний",
		"cross":    "межорганизационный",
		"public":   "публичный",
	},
}

// StaffSVisibilityScopeLangLabels 获取多语言标签
func StaffSVisibilityScopeLangLabels(langs ...string) (map[string]string, bool) {
	return lang.MatchContent(staffSVisibilityScopeLangMap, langs)
}

// String 转换为字符串
func (t StaffSVisibilityScope) String() string {
	return string(t)
}

// Label 获取标签
func (t StaffSVisibilityScope) Label() string {
	return StaffSVisibilityScopeLabels()[t.String()]
}

// LangLabel 获取多语言标签
func (t StaffSVisibilityScope) LangLabel(langs ...string) (string, bool) {
	labels, b := StaffSVisibilityScopeLangLabels(langs...)
	if !b {
		return t.Label(), false
	}
	return labels[t.String()], true
}

// Values 保持既有 Schema 的默认枚举集合，不自动开启个人范围。
func (t StaffSVisibilityScope) Values() []string {
	return StaffSVisibilityScopeValues()
}

// IsValid 仅校验员工范围，个人范围由显式启用它的 Schema 校验。
func (t StaffSVisibilityScope) IsValid() bool {
	switch t {
	case StaffSVisibilityScopeInternal, StaffSVisibilityScopeCross, StaffSVisibilityScopePublic, StaffSVisibilityScopeNone:
		return true
	}
	return false
}
