package agentdata

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Synthetic 生成单题受托登记用的规范事实。契约和受众取自外层已核准的题版及计划。
// 题面只含正式可见字段，不能添加样本键、题族、隐藏判据或预期引用。
func Synthetic(contract string, in Input) (string, bool) {
	if _, ok := Prompt(contract, in); !ok {
		return "", false
	}
	b, err := json.Marshal(in)
	if err != nil || len(b) > MaxMessageBytes {
		return "", false
	}
	return string(b), true
}

// ParseSynthetic 拒绝未知键、重复键及非规范编码，保证题面与受托摘要逐字一致。
func ParseSynthetic(contract, raw string) (Input, bool) {
	var in Input
	if len(raw) == 0 || len(raw) > MaxMessageBytes || json.Unmarshal([]byte(raw), &in) != nil {
		return Input{}, false
	}
	if normalized, ok := Synthetic(contract, in); !ok || normalized != raw {
		return Input{}, false
	}
	return in, true
}

// Prompt 按正式业务所用顺序拼出受托试验的用户消息。模型专口拒绝替换字符和超限输入。
// 任何一项不满足都应在消耗保留题前拒绝，不能裁剪附言、问题或依据。
func Prompt(contract string, in Input) (string, bool) {
	return prompt(Render(contract, in))
}

// prompt 按合成用例生成可用于校验的提示内容。
func prompt(r Rendered, ok bool) (string, bool) {
	if !ok {
		return "", false
	}
	var b strings.Builder
	b.WriteString(r.Prompt)
	for _, s := range r.Passages {
		b.WriteString(PassageSeparator)
		b.WriteString(s)
	}
	if b.Len() > MaxMessageBytes || strings.ContainsRune(b.String(), utf8.RuneError) {
		return "", false
	}
	return b.String(), true
}

// ParsePrompt 只接受 Render 生成的规范结构，拒绝重名字段、未知键和附加指令。
func ParsePrompt(profile, raw string) (Input, bool) {
	var in Input
	if len(raw) > MaxMessageBytes {
		return Input{}, false
	}
	parts := strings.SplitN(raw, PassageSeparator, maxFacts+2)
	if len(parts) > maxFacts+1 {
		return Input{}, false
	}
	var fields map[string]string
	if json.Unmarshal([]byte(parts[0]), &fields) != nil {
		return Input{}, false
	}
	in.Goal, in.Criteria, in.Question = fields["goal"], fields["criteria"], fields["question"]
	for _, part := range parts[1:] {
		var f Fact
		if json.Unmarshal([]byte(part), &f) != nil {
			return Input{}, false
		}
		in.Facts = append(in.Facts, f)
	}
	canonical, ok := Prompt(profile, in)
	if !ok || canonical != raw {
		return Input{}, false
	}
	return in, true
}
