package agentcontract

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"unicode/utf8"
)

// Stage 声明一个有界顺序节点。键由来源选择，执行种类和可引用的输入由平台限制。
// 输出槽以节点键寻址。外部输入由来源在受理时冻结，只能由首个 gate 引入。
type Stage struct {
	PrefixBytes  int      `json:"prefixBytes,omitempty" yaml:"prefixBytes,omitempty"`
	PrefixDigest string   `json:"prefixDigest,omitempty" yaml:"prefixDigest,omitempty"`
	Key          string   `json:"key" yaml:"key"`
	Kind         string   `json:"kind" yaml:"kind"`
	Inputs       []string `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Schema       string   `json:"schema,omitempty" yaml:"schema,omitempty"`
}

const (
	Gate           = "gate"
	Infer          = "infer"
	Attest         = "attest"
	ReadProjection = "read"
	Deliver        = "deliver"
)

// 第一个交付档位只支持一次来源核验或只读投影，前后各有一次推理。
// 允许读取时，最后一次推理可以同时消费原问题和投影，不得消费未经核验的第一次推理输出。
func (e Entry) validStages() bool {
	if len(e.Stages) == 0 {
		return true
	}
	if e.Profile != ProfileSuggestion || !slices.Contains(e.Paths, "adk") || len(e.Stages) != 5 {
		return false
	}
	stages := e.Stages
	keys := map[string]bool{}
	for _, s := range stages {
		if s.Key == "agent-1" || s.Key == "agent-2" || len(s.Key) > 32 || !identifier.MatchString(s.Key) || keys[s.Key] || len(s.Inputs) > 2 {
			return false
		}
		for _, k := range s.Inputs {
			if !keys[k] {
				return false
			}
		}
		if s.Kind == Infer {
			if s.PrefixBytes < 1 || s.PrefixBytes > 8192 || !hashPattern.MatchString(s.PrefixDigest) {
				return false
			}
		} else if s.Schema != "" || s.PrefixBytes != 0 || s.PrefixDigest != "" {
			return false
		}
		keys[s.Key] = true
	}
	a, b, c, d, z := stages[0], stages[1], stages[2], stages[3], stages[4]
	if a.Kind != Gate || len(a.Inputs) != 0 || b.Kind != Infer || !slices.Equal(b.Inputs, []string{a.Key}) ||
		!formatID.MatchString(b.Schema) || len(b.Schema) > 32 || b.Schema == e.Result ||
		!slices.Equal(c.Inputs, []string{b.Key}) || d.Kind != Infer || d.Schema != e.Result ||
		z.Kind != Deliver || !slices.Equal(z.Inputs, []string{c.Key, d.Key}) {
		return false
	}
	switch c.Kind {
	case Attest:
		return len(e.Tools) == 0 && slices.Equal(d.Inputs, []string{c.Key})
	case ReadProjection:
		return slices.Equal(e.Tools, []string{c.Key}) && slices.Equal(d.Inputs, []string{a.Key, c.Key})
	}
	return false
}

// Sequence 从本地核准的目录读取，工作负载和观测均不能指定或重排此顺序。
func (e Entry) Sequence() ([5]string, bool) {
	if e.Disabled {
		return [5]string{}, false
	}
	return e.declaredSequence()
}

// declaredSequence 从声明恢复固定长度的阶段顺序，供配置及历史结算使用。
func (e Entry) declaredSequence() ([5]string, bool) {
	var keys [5]string
	if len(e.Stages) == 0 || !e.validStages() {
		return keys, false
	}
	for i, stage := range e.Stages {
		keys[i] = stage.Key
	}
	return keys, true
}

// HasPrefix 校验来源持有的静态指令，剩余内容按步骤输入结构独立核验。
func (s Stage) HasPrefix(prompt string) bool {
	if s.Kind != Infer || s.PrefixBytes < 1 || s.PrefixBytes > len(prompt) || !utf8.ValidString(prompt[:s.PrefixBytes]) {
		return false
	}
	digest := sha256.Sum256([]byte(prompt[:s.PrefixBytes]))
	return hex.EncodeToString(digest[:]) == s.PrefixDigest
}

// DeclaredInputs 按受审声明返回每步实际需要的前序产物下标。仅用于取证和核验，
// 已停用的操作仍可核账，派发必须另查当前权限。
func (c *Catalog) DeclaredInputs(contract string) ([][]int, bool) {
	e, ok := c.declaredEvaluation(contract)
	if !ok || len(e.Stages) == 0 || !e.validStages() {
		return nil, false
	}
	slots := map[string]int{}
	out := make([][]int, len(e.Stages))
	for i, s := range e.Stages {
		for _, from := range s.Inputs {
			out[i] = append(out[i], slots[from])
		}
		slots[s.Key] = i
	}
	return out, true
}
