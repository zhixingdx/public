// Package projectproposal 提供项目建议的纯契约渲染、结构校验和修订判断。项目服务与隔离试验使用同一份规则。
// 这里没有访问项目、获取授权、改写进度或采纳建议的能力。
package projectproposal

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

type Proposal struct {
	Text    string
	Sources []string
	Items   []struct{ Kind, Title, Text, Criteria string }
}

// SourceIDs 返回题内合法且唯一的编号，顺序与送模、评阅材料一致。空选材或编号无效返回 nil。
func (in Input) SourceIDs() []string {
	if len(in.Facts) == 0 || len(in.Facts) > maxFacts {
		return nil
	}
	ids := make([]string, 0, len(in.Facts))
	for _, f := range in.Facts {
		if !factID.MatchString(f.ID) || slices.Contains(ids, f.ID) {
			return nil
		}
		ids = append(ids, f.ID)
	}
	return ids
}

// ValidSources 验证已解析题面中的引用。一次传入互斥列表，允许重叠的备选依据应分开调用。
// 必引是否非空、问答需要哪些依据等隐藏判据由对应评估器另验，不能在运行时暴露。
func ValidSources(in Input, lists ...[]string) bool {
	selected := in.SourceIDs()
	return len(selected) != 0 && subsetOf(selected, lists...)
}

func subsetOf(selected []string, lists ...[]string) bool {
	seen := map[string]bool{}
	for _, ids := range lists {
		if len(ids) > len(selected)-len(seen) {
			return false
		}
		for _, id := range ids {
			if seen[id] || !slices.Contains(selected, id) {
				return false
			}
			seen[id] = true
		}
	}
	return true
}

// Parse 严格限定结构、文本和来源。模型只能从本轮获准材料中选择依据。
func Parse(raw, op string, selected []string) (Proposal, bool) {
	var zero, result Proposal
	if len(raw) > MaxOutputBytes || len(selected) > maxFacts || instruction(op, false) == "" || !utf8.ValidString(raw) || !canonicalKeys(raw, op) {
		return zero, false
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF || len(result.Text) > MaxTextBytes || len(result.Items) > maxFacts || op != "previewPlan" && len(result.Items) != 0 {
		return zero, false
	}
	if op == "previewPlan" && len(result.Items) == 0 || op != "previewPlan" && (strings.TrimSpace(result.Text) == "" || len(result.Sources) == 0) {
		return zero, false
	}
	if !subsetOf(selected, result.Sources) {
		return zero, false
	}
	for _, it := range result.Items {
		if it.Kind != "task" && it.Kind != "deliverable" || strings.TrimSpace(it.Title) == "" || strings.TrimSpace(it.Criteria) == "" ||
			utf8.RuneCountInString(it.Title) > 200 || strings.ContainsAny(it.Title, "\n\r\x00") || len(it.Criteria) > maxField || len(it.Text) > maxField {
			return zero, false
		}
	}
	return result, true
}

// 标准 JSON 解码器会合并重复字段且忽略大小写。模型输出只能按契约逐项解释一次。
func canonicalKeys(raw, op string) bool {
	dec := json.NewDecoder(strings.NewReader(raw))
	return readObject(dec, op, true)
}

func readObject(dec *json.Decoder, op string, top bool) bool {
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok || seen[key] {
			return false
		}
		seen[key] = true
		switch {
		case top && key == "items" && op == "previewPlan":
			if t, err = dec.Token(); err != nil || t != json.Delim('[') {
				return false
			}
			for dec.More() {
				if !readObject(dec, op, false) {
					return false
				}
			}
			if t, err = dec.Token(); err != nil || t != json.Delim(']') {
				return false
			}
		case top && key == "sources":
			var ids []string
			if dec.Decode(&ids) != nil || ids == nil || slices.Contains(ids, "") {
				return false
			}
		case key == "text" || !top && (key == "kind" || key == "title" || key == "criteria"):
			t, err = dec.Token()
			if _, ok := t.(string); !ok || err != nil {
				return false
			}
		default:
			return false
		}
	}
	t, err := dec.Token()
	return err == nil && t == json.Delim('}')
}

// MaterialChanged 判断建议生成后资料是否变动。身份、授权和锁由项目服务负责。
func MaterialChanged(captured, current int64) bool {
	return captured != current
}
