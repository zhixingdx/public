package projectproposal

import (
	"encoding/json"
	"strings"
)

const ProgressContract = "project-progress-v1"

// Synthetic 生成单题受托登记用的规范事实。是否为已核准的合成材料另由服务端按题面摘要校验。
// 输入只允许项目目标、验收口径与有序事实，题组名称、判据和预期引用不属于此结构。
func Synthetic(in Input) (string, bool) {
	if in.Question != "" {
		return "", false
	}
	if _, ok := ProgressPrompt(in); !ok {
		return "", false
	}
	b, e := json.Marshal(in)
	if e != nil || len(b) > 65536 {
		return "", false
	}
	return string(b), true
}

// ParseSynthetic 拒绝未知键、重复键及非规范编码，保证题面与受托摘要逐字一致。
func ParseSynthetic(raw string) (Input, bool) {
	var in Input
	if len(raw) == 0 || len(raw) > 65536 || json.Unmarshal([]byte(raw), &in) != nil {
		return Input{}, false
	}
	if normalized, ok := Synthetic(in); !ok || normalized != raw {
		return Input{}, false
	}
	return in, true
}

// ProgressPrompt 与正式业务使用同一份渲染和片段顺序。完整消息超限时拒绝，不截断事实。
func ProgressPrompt(in Input) (string, bool) {
	r, ok := Render("draftProgress", in)
	if !ok {
		return "", false
	}
	var b strings.Builder
	b.WriteString(r.Prompt)
	for _, s := range r.Passages {
		b.WriteString("\n\n[资料片段]\n")
		b.WriteString(s)
	}
	if b.Len() > 65536 {
		return "", false
	}
	return b.String(), true
}
