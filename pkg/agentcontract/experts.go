package agentcontract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
)

// ExpertPlan 只描述既有员工入口的只读协作，不授予任何业务访问能力。
// 顺序、串并行和字段集合均纳入证明。模型只能选择服务端已编译的分支，不能指定材料。
type ExpertPlan struct {
	TenantID  string         `json:"tenantID"`
	Realm     string         `json:"realm"`
	Purpose   string         `json:"purpose"`
	AgentID   string         `json:"agentID"`
	VersionID string         `json:"versionID"`
	Parallel  bool           `json:"parallel"`
	Branches  []ExpertBranch `json:"branches"`
}

type ExpertBranch struct {
	BindingID string   `json:"bindingID"`
	ScopeType string   `json:"scopeType"`
	ScopeID   string   `json:"scopeID"`
	AgentID   string   `json:"agentID"`
	VersionID string   `json:"versionID"`
	Fields    []string `json:"fields"`
}

var expertKey = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$")

// Valid 核验专家执行计划中的约束与引用关系。
func (p ExpertPlan) Valid() bool {
	if len(p.Branches) < 1 || len(p.Branches) > 2 || p.Parallel && len(p.Branches) != 2 || p.TenantID == "0" {
		return false
	}
	for _, v := range []string{p.TenantID, p.Realm, p.Purpose, p.AgentID, p.VersionID} {
		if !expertKey.MatchString(v) {
			return false
		}
	}
	seen := map[string]bool{"a" + p.AgentID: true, "v" + p.VersionID: true}
	for _, b := range p.Branches {
		for _, v := range []string{b.BindingID, b.ScopeID, b.AgentID, b.VersionID} {
			if !expertKey.MatchString(v) {
				return false
			}
		}
		if b.ScopeType != "domain" && b.ScopeType != "catalog" || seen["b"+b.BindingID] || seen["a"+b.AgentID] || seen["v"+b.VersionID] || len(b.Fields) > 8 {
			return false
		}
		seen["b"+b.BindingID], seen["a"+b.AgentID], seen["v"+b.VersionID] = true, true, true
		fields := map[string]bool{}
		for _, f := range b.Fields {
			if !expertKey.MatchString(f) || fields[f] || f == "constructor" || f == "prototype" {
				return false
			}
			fields[f] = true
		}
	}
	return true
}

// Digest 生成能够区分不同专家计划的稳定标识。
func (p ExpertPlan) Digest() string {
	if !p.Valid() {
		return ""
	}
	b, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append([]byte("staff-experts/v1\n"), b...))
	return hex.EncodeToString(sum[:])
}
