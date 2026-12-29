package agentdata

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Input 只含当前操作者获准使用的结构化字段，不包含模型、身份、角色或权限设置。
// Question 在建议中是可选附言，在问答中是原始问题。盲评与送模均保持原文。
type Input struct {
	Goal, Criteria, Question string
	Facts                    []Fact
}

type Fact struct {
	ID, Kind, Title, Content, Criteria, Status string
	DueAt                                      int64
}

// Rendered 的两个切片按选材顺序一一对应。无选材的建议不能扩展为全库检索。
type Rendered struct {
	Prompt                string
	DocumentIDs, Passages []string
}

const (
	ItemsProfile = "binding_proof_v1"
	// MaxMessageBytes 分别限制合成题原文与拼入资料后的完整用户消息。
	MaxMessageBytes = 65536
	// MaxOutputBytes 是原始响应字节上限，MaxTextBytes 是解码后的正文 UTF-8 字节上限。
	MaxOutputBytes = 60000
	MaxTextBytes   = 16000
	// PassageSeparator 与正式调用的资料片段边界一致。
	PassageSeparator = "\n\n[资料片段]\n"
	maxFacts         = 20
	maxPassages      = 60000
	maxPrompt        = 16000
	maxField         = 8000
)

var factID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,15}$`)
var kindID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// promptFields 按输入字段组织交给模型的提示内容。
func promptFields(in Input) map[string]string {
	return map[string]string{"goal": in.Goal, "criteria": in.Criteria, "question": in.Question}
}

// Render 只有正式授权和合成样本共用的结构规则。事实类别及其含义由来源复核。
func Render(profile string, in Input) (Rendered, bool) {
	var zero, out Rendered
	if profile != ItemsProfile && (!IsProfile(profile) || len(in.Facts) == 0) || profile == QAProfile && strings.TrimSpace(in.Question) == "" {
		return zero, false
	}
	fields := promptFields(in)
	for _, field := range fields {
		if len(field) > maxField || !utf8.ValidString(field) {
			return zero, false
		}
	}
	body, err := json.Marshal(fields)
	if err != nil || len(body) > maxPrompt {
		return zero, false
	}
	out, ok := in.renderFacts()
	if !ok {
		return zero, false
	}
	out.Prompt = string(body)
	return out, true
}

// renderFacts 将选材校验和编码集中在一处，资料总量按编码后的实际字节数计算。
func (in Input) renderFacts() (Rendered, bool) {
	var zero, out Rendered
	out.DocumentIDs = in.SourceIDs()
	if len(out.DocumentIDs) != len(in.Facts) {
		return zero, false
	}
	size := 0
	for _, f := range in.Facts {
		if !kindID.MatchString(f.Kind) || f.DueAt < 0 ||
			!utf8.ValidString(f.Title) || !utf8.ValidString(f.Content) || !utf8.ValidString(f.Criteria) || !utf8.ValidString(f.Status) ||
			len(f.Title)+len(f.Content)+len(f.Criteria)+len(f.Status) > maxPassages-size {
			return zero, false
		}
		encoded, err := json.Marshal(f)
		size += len(encoded)
		if err != nil || size > maxPassages {
			return zero, false
		}
		out.Passages = append(out.Passages, string(encoded))
	}
	return out, true
}
