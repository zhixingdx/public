// Package agentcontract 登记受控的受托操作。质量校验器仅用于解释输入输出，
// 正式用途、受众、证明和命令归属始终按原始契约核验。
package agentcontract

import (
	"strings"

	"github.com/zhixingdx/public/pkg/agentdata"
	"github.com/zhixingdx/public/pkg/rubric"
)

// Evaluation 支持独立的合成题、评阅和组织证明，不开放普通会话或只需登记证明的操作。
func (c *Catalog) Evaluation(contract string) (Entry, bool) {
	e, ok := c.declaredEvaluation(contract)
	if !ok || e.Disabled {
		return Entry{}, false
	}
	return e, true
}

// Instruction 只加入批准的静态前缀，技术档位规定的结构约束由正式运行及合成试验共同装配。
func (c *Catalog) Instruction(e Entry, instruction string) (string, bool) {
	known, ok := c.Lookup(e.Source, e.Action, e.Version)
	if !ok || known.Digest != e.Digest || strings.TrimSpace(instruction) == "" {
		return "", false
	}
	if text := c.text[known.Key()]; text != "" {
		return text + "\n\n" + instruction, true
	}
	return instruction, true
}

// Validator 仅在解析材料、输出和评阅标注时映射到受控校验器，不允许据此替换证明用途。
func Validator(contract string) string {
	return Active().validator(contract)
}

// validator 从当前活动目录定位契约使用的校验规则。
func (c *Catalog) validator(contract string) string {
	e, ok := c.Evaluation(contract)
	if !ok {
		return ""
	}
	return validatorFor(e)
}

// DeclaredValidator 仅用于启动时核验登记题的形状与核对已交证的原单结算。它包含停用项，不用于执行、取回与评阅。
func DeclaredValidator(contract string) string {
	e, ok := Active().declaredEvaluation(contract)
	if !ok {
		return ""
	}
	return validatorFor(e)
}

// validatorFor 从已匹配的操作条目选择结果校验标识。
func validatorFor(e Entry) string {
	switch e.Profile {
	case ProfileSuggestion:
		if len(e.Stages) == 5 && e.Stages[2].Kind == Attest {
			return agentdata.ProposalProfile
		}
		return agentdata.QAProfile
	case ProfileAsyncScoring:
		return rubric.Units
	case ProfileScoring:
		return rubric.Decimal
	}
	return ""
}

// Supports 按契约和受众检查当前是否可调用。
func Supports(contract, audience string) bool {
	e, ok := Active().Evaluation(contract)
	return ok && e.Supports(audience)
}

// Path 将操作可用性进一步限定在声明路径内。
func Path(contract, audience, path string) bool {
	e, ok := Active().Evaluation(contract)
	return ok && e.Supports(audience) && e.AllowsPath(path)
}

// Operation 提取给定契约允许的正式动作。
func Operation(contract string) string {
	e, ok := Active().Evaluation(contract)
	if !ok {
		return ""
	}
	return e.Key()
}

// Formal 仅在模型用途唯一时推断。需要区分契约版本时用 ModelOperation 直接查证。
func Formal(service, action string) string {
	var contract string
	c := Active()
	for _, e := range c.Operations() {
		if e.Source == service && e.ModelAction == action {
			if _, ok := c.Evaluation(e.Result); !ok {
				continue
			}
			if contract != "" {
				return ""
			}
			contract = e.Result
		}
	}
	return contract
}

// TemplateDigest 返回声明模板的内容摘要供调用方比对。
func TemplateDigest(contract string) string {
	e, _ := Active().Evaluation(contract)
	return e.TemplateDigest
}

// Intermediate 按启用的唯一声明查找中间产物。中间产物不能用于独立评测或正式交付。
func (c *Catalog) Intermediate(contract string) (Entry, bool) {
	for _, e := range c.Operations() {
		if len(e.Stages) == 5 && e.Stages[1].Schema == contract {
			return e, true
		}
	}
	return Entry{}, false
}

// IsSuggestionResult 包括无需独立评测的结构化建议。此判断只用于选择输出约束。
func IsSuggestionResult(contract string) bool {
	c := Active()
	if c == nil {
		return false
	}
	e, ok := c.entries[c.byResult[contract]]
	return ok && !e.Disabled && e.Profile == ProfileSuggestion
}

// MaxOutputBytes 查询当前契约结果的字节预算。
func MaxOutputBytes(contract string) int {
	if e, ok := Active().Intermediate(contract); ok {
		if e.Stages[2].Kind == ReadProjection {
			return 512
		}
		return agentdata.MaxOutputBytes
	}
	v := Validator(contract)
	if rubric.IsProfile(v) {
		return rubric.MaxOutputBytes
	}
	if IsSuggestionResult(contract) {
		return agentdata.MaxOutputBytes
	}
	return 0
}

// MaxTextBytes 查询契约单段文本的长度限制。
func MaxTextBytes(contract string) int {
	if e, ok := Active().Intermediate(contract); ok {
		if e.Stages[2].Kind == ReadProjection {
			return 512
		}
		return agentdata.MaxTextBytes
	}
	if IsSuggestionResult(contract) {
		return agentdata.MaxTextBytes
	}
	return 0
}

// EvaluationProfile 返回评估结果对应的校验配置档。
func EvaluationProfile(contract string) string { return Validator(contract) }

// SuggestionPrompt 根据本地核准的操作选择格式。静态指令单独从该项的模板注入。
func SuggestionPrompt(contract string, in agentdata.Input) (string, bool) {
	return agentdata.Prompt(Validator(contract), in)
}

// ParseSynthetic 只接受规范题面。不能夹带未知字段或空记录。
func ParseSynthetic(contract, raw string) (agentdata.Input, bool) {
	in, ok := agentdata.ParseSynthetic(Validator(contract), raw)
	if !ok {
		return agentdata.Input{}, false
	}
	if _, ok := SuggestionPrompt(contract, in); !ok {
		return agentdata.Input{}, false
	}
	return in, true
}

// FlowKeys 从判定端自身的受审目录取得合法顺序。单轮用途没有可用序列。
func (c *Catalog) FlowKeys(contract string) ([5]string, bool) {
	if _, ok := c.Evaluation(contract); !ok {
		return [5]string{}, false
	}
	return c.DeclaredFlowKeys(contract)
}

// DeclaredFlowKeys 供已冻结的历史原单核对格式，不能代替启用状态和受众检查。
func (c *Catalog) DeclaredFlowKeys(contract string) ([5]string, bool) {
	e, ok := c.declaredEvaluation(contract)
	if !ok || e.Profile != ProfileSuggestion {
		return [5]string{}, false
	}
	return e.declaredSequence()
}
