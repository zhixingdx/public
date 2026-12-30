package agentcontract

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// ExpertContract 是员工只读协作的合成回归。位置在建单前固定，完成顺序不参与编号。
const ExpertContract = "exp-v1"

func ExpertStep(position int) string {
	if position < 0 || position > 3 {
		return ""
	}
	return [...]string{"expert-1", "expert-2", "expert-3", "expert-4"}[position]
}

func ExpertPosition(step string) int {
	for i := range 4 {
		if step == ExpertStep(i) {
			return i
		}
	}
	return -1
}

// ExpertInputs 只允许已经按字段登记的合成题。要求规范对象，防止不同解析器对重名键和数值产生分歧。
// 根请求和两个分支分别从原题独立生成。子任务不会收到根对话或另一支的输出。
func (p ExpertPlan) ExpertInputs(sample string) ([3]string, bool) {
	var out [3]string
	if !p.Valid() || len(p.Branches) != 2 || len(sample) == 0 || len(sample) > 4096 || !utf8.ValidString(sample) {
		return out, false
	}
	data := map[string]string{}
	if json.Unmarshal([]byte(sample), &data) != nil || len(data) == 0 || len(data) > 16 {
		return out, false
	}
	normalized, err := json.Marshal(data)
	if err != nil || string(normalized) != sample {
		return out, false
	}
	used := map[string]bool{}
	for i, b := range p.Branches {
		if len(b.Fields) == 0 {
			return out, false
		}
		sub := map[string]string{}
		for _, f := range b.Fields {
			v := data[f]
			if strings.TrimSpace(v) == "" || len(v) > 512 || strings.ContainsAny(v, "\x00\uFFFD") {
				return out, false
			}
			used[f] = true
			sub[f] = v
		}
		input, _ := json.Marshal(struct {
			Purpose string            `json:"purpose"`
			Fields  map[string]string `json:"fields"`
		}{p.Purpose, sub})
		out[i+1] = string(input)
	}
	if len(used) != len(data) {
		return out, false
	}
	// 根决策只拿获准的分支标识和用途，字段值留给各自的专家。
	body, _ := json.Marshal(struct {
		Purpose  string    `json:"purpose"`
		Branches [2]string `json:"branches"`
	}{p.Purpose, [2]string{p.Branches[0].BindingID, p.Branches[1].BindingID}})
	out[0] = string(body)
	return out, true
}

func (p ExpertPlan) ExpertDecision() string {
	if !p.Valid() || len(p.Branches) != 2 {
		return ""
	}
	body, _ := json.Marshal([2]string{p.Branches[0].BindingID, p.Branches[1].BindingID})
	return string(body)
}

// JoinExpertResults 保留分支顺序。汇合时模型服务按原单独立校验每个结果。
func JoinExpertResults(results [2]string) string {
	for _, v := range results {
		if strings.TrimSpace(v) == "" || len(v) > 8192 || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\uFFFD") {
			return ""
		}
	}
	b, err := json.Marshal(results)
	if err != nil || len(b) > 24576 {
		return ""
	}
	return string(b)
}
