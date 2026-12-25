// Package projectproposal 提供项目建议的纯输出校验和修订判断。项目服务与隔离试验使用同一份规则。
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

// Parse 严格限定结构、文本和来源。模型只能从本轮获准材料中选择依据。
func Parse(raw, op string, selected []string) (Proposal, bool) {
	var zero, result Proposal
	if len(raw) > 60000 || !slices.Contains([]string{"previewPlan", "draftProgress", "askProject"}, op) {
		return zero, false
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF || len(result.Text) > 16000 || len(result.Items) > 20 || op != "previewPlan" && len(result.Items) != 0 {
		return zero, false
	}
	if op == "previewPlan" && len(result.Items) == 0 || op != "previewPlan" && (strings.TrimSpace(result.Text) == "" || len(result.Sources) == 0) {
		return zero, false
	}
	for i, id := range result.Sources {
		if !slices.Contains(selected, id) || slices.Contains(result.Sources[:i], id) {
			return zero, false
		}
	}
	for _, it := range result.Items {
		if it.Kind != "task" && it.Kind != "deliverable" || strings.TrimSpace(it.Title) == "" || strings.TrimSpace(it.Criteria) == "" ||
			utf8.RuneCountInString(it.Title) > 200 || strings.ContainsAny(it.Title, "\n\r\x00") || len(it.Criteria) > 8000 || len(it.Text) > 8000 {
			return zero, false
		}
	}
	return result, true
}

// MaterialChanged 判断建议生成后资料是否变动。身份、授权和锁由项目服务负责。
func MaterialChanged(captured, current int64) bool {
	return captured != current
}
