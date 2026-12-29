package agentdata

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
	if len(raw) > MaxOutputBytes || len(selected) > maxFacts || !IsProfile(op) && op != ItemsProfile || !utf8.ValidString(raw) || !canonicalKeys(raw, op) {
		return zero, false
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF || len(result.Text) > MaxTextBytes || len(result.Items) > maxFacts || op != ItemsProfile && len(result.Items) != 0 {
		return zero, false
	}
	if op == ItemsProfile && len(result.Items) == 0 || op != ItemsProfile && (strings.TrimSpace(result.Text) == "" || len(result.Sources) == 0) {
		return zero, false
	}
	if !subsetOf(selected, result.Sources) {
		return zero, false
	}
	for _, it := range result.Items {
		if !kindID.MatchString(it.Kind) || strings.TrimSpace(it.Title) == "" || strings.TrimSpace(it.Criteria) == "" ||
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

// readObject 读取结构化建议中的对象并校验其数据形态。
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
		case top && key == "items" && op == ItemsProfile:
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
