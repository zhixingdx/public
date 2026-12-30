// Package boundexecution 校验异步单轮操作的冻结执行规格和工作负载归属。
package boundexecution

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	pb "github.com/zhixingdx/public/api/shared/ai/v1"
	"github.com/zhixingdx/public/pkg/agentcontract"
	"github.com/zhixingdx/public/pkg/rubric"
)

// Contract 的格式名可由行业独立发布。物理字段、整数单位与引用边界由评分档位固定。
type Contract struct {
	Entry                       agentcontract.Entry
	InputVersion, OutputVersion string
	PromptVersion, PromptDigest string
	prefix                      string
}

// Resolve 只接受启用中的异步、单轮、服务主体评分。外部操作必须有已校验的静态模板。
func Resolve(c *agentcontract.Catalog, source, action, version string) (Contract, bool) {
	e, ok := c.Lookup(source, action, version)
	if !ok || e.Profile != agentcontract.ProfileAsyncScoring || !e.Supports("service") || !e.AllowsPath("direct") || len(e.Tools) > 0 {
		return Contract{}, false
	}
	text, ok := c.TemplateText(source, action, version)
	name, revision, valid := strings.Cut(e.Template, "/")
	if !ok || !valid || e.TemplateDigest != agentcontract.TemplateChecksum(name, revision, text) {
		return Contract{}, false
	}
	return Contract{Entry: e, InputVersion: e.Material, OutputVersion: e.Result, PromptVersion: e.Template, PromptDigest: e.TemplateDigest, prefix: text + "\n\n"}, true
}

// System 核实绑定时已经装入获准模板，避免在派发时重复拼接。
func (c Contract) System(instruction string) string {
	body, ok := strings.CutPrefix(instruction, c.prefix)
	if !ok || c.prefix == "" || strings.TrimSpace(body) == "" || strings.HasPrefix(body, c.prefix) {
		return ""
	}
	return instruction
}

// VerifySpec 复算完整规格，调用方还需按原单核对租户、渠道、绑定、版本和地域授权。
func (c Contract) VerifySpec(tenant string, s *pb.BoundExecutionSpec) bool {
	return s != nil && len(s.ProtoReflect().GetUnknown()) == 0 && s.Binding != nil && len(s.Binding.ProtoReflect().GetUnknown()) == 0 && c.Entry.Digest != "" && s.ContractVersion == c.Entry.Version && s.OperationDigest == c.Entry.Digest &&
		tenant != "" && s.AssetTenantId == tenant && s.AgentId != "" && s.AgentVersionId != "" && s.ModelId != "" && s.ConfigVersionId != "" &&
		s.InputSchemaVersion == c.InputVersion && s.OutputSchemaVersion == c.OutputVersion &&
		s.PromptTemplateVersion == c.PromptVersion && s.PromptTemplateDigest == c.PromptDigest &&
		s.InputSchemaDigest == rubric.Digest([]byte(rubric.InputSchema)) && s.OutputSchemaDigest == rubric.Digest([]byte(rubric.OutputSchema)) &&
		s.MaxTokens > 0 && s.MaxTokens <= 1_048_576 && s.GetTemperature() == "0" && s.RequireDeploymentVersion && s.GetDeploymentVersion() != "" &&
		rubric.ValidDigest(s.InstructionDigest) && rubric.ValidDigest(s.ParametersDigest) && rubric.ValidDigest(s.RoutingPolicyDigest) &&
		rubric.ValidDigest(s.SpecDigest) && s.SpecDigest == SpecDigest(c.Entry.Source, tenant, c.Entry.Action, s)
}

// encoding/json 即使禁用 HTML 转义也会额外转义两种分隔符。先跳过成对的反斜杠，
// 避免把原文中反斜杠加字面数字的组合误读为分隔符。
var jsonSeparators = strings.NewReplacer("\\\\", "\\\\", "\\u2028", "\u2028", "\\u2029", "\u2029")

// SpecDigest 按 v3 编码字段 1 至 18、20 至 24，固定操作版本和目录摘要。
// 固定键的字典序等于 UTF-16 序，禁止 HTML 转义并移除 Encoder 写入的换行。
func SpecDigest(caller, t, purpose string, s *pb.BoundExecutionSpec) string {
	ref := s.GetBinding()
	if ref.GetMode() != "pinned" || ref.BindingId == "" || ref.BindingVersionId == "" || ref.AccessRevision <= 0 || ref.SecurityRevision <= 0 || s.ContractVersion == "" || !rubric.ValidDigest(s.OperationDigest) || s.Realm == "" || !rubric.ValidDigest(s.TargetDigest) {
		return ""
	}
	config := map[string]any{
		"contract_version": s.ContractVersion, "operation_digest": s.OperationDigest, "realm": s.Realm, "target_digest": s.TargetDigest,
		"binding":         map[string]string{"binding_id": ref.BindingId, "mode": ref.Mode, "binding_version_id": ref.BindingVersionId, "access_revision": strconv.FormatInt(ref.AccessRevision, 10), "security_revision": strconv.FormatInt(ref.SecurityRevision, 10)},
		"asset_tenant_id": s.AssetTenantId, "agent_id": s.AgentId, "agent_version_id": s.AgentVersionId, "model_id": s.ModelId, "config_version_id": s.ConfigVersionId,
		"prompt_template_version": s.PromptTemplateVersion, "input_schema_version": s.InputSchemaVersion, "output_schema_version": s.OutputSchemaVersion, "instruction_digest": s.InstructionDigest,
		"prompt_template_digest": s.PromptTemplateDigest, "input_schema_digest": s.InputSchemaDigest, "output_schema_digest": s.OutputSchemaDigest, "parameters_digest": s.ParametersDigest,
		"max_tokens": s.MaxTokens, "routing_policy_digest": s.RoutingPolicyDigest, "require_deployment_version": s.RequireDeploymentVersion,
	}
	if s.Temperature != nil {
		config["temperature"] = *s.Temperature
	}
	if s.DeploymentVersion != nil {
		config["deployment_version"] = *s.DeploymentVersion
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if encoder.Encode([]any{"bound-execution.v3", caller, t, purpose, config}) != nil {
		return ""
	}
	return rubric.Digest([]byte(jsonSeparators.Replace(strings.TrimSuffix(buf.String(), "\n"))))
}
