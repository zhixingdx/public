// Package agentcontract 登记可与正式办理逐项对照的单轮业务协议。
// 业务受众、正式下游调用动作和评测操作者分开核对。
package agentcontract

import (
	"github.com/zhixingdx/public/pkg/projectproposal"
	"github.com/zhixingdx/public/pkg/scoreproposal"
)

func Supports(contract, audience string) bool {
	return projectproposal.Supports(contract, audience) || scoreproposal.Supports(contract, audience)
}

func Path(contract, audience, path string) bool {
	return Supports(contract, audience) && (path == "direct" || contract == projectproposal.ProgressContract && path == "adk")
}

func Operation(contract string) string {
	if op := projectproposal.Operation(contract); op != "" {
		return op
	}
	return scoreproposal.Operation(contract)
}

// Formal 对应发给基础模型的操作。测评业务层使用 assessment.grading，模型侧使用 grading。
func Formal(service, action string) string {
	if service == "shared-project" {
		return projectproposal.Contract(action)
	}
	return scoreproposal.Contract(service, action)
}

func TemplateDigest(contract string) string {
	if action := projectproposal.Action(contract); action != "" {
		return projectproposal.TemplateDigest(action)
	}
	return scoreproposal.TemplateDigest(contract)
}

func MaxOutputBytes(contract string) int {
	if scoreproposal.Operation(contract) != "" {
		return scoreproposal.MaxOutputBytes
	}
	if projectproposal.Action(contract) != "" {
		return projectproposal.MaxOutputBytes
	}
	return 0
}

func MaxTextBytes(contract string) int {
	if projectproposal.Action(contract) != "" {
		return projectproposal.MaxTextBytes
	}
	return 0
}
