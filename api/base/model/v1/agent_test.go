package model

import "testing"

func TestAgentAssemblyDigest(t *testing.T) {
	const system = "你是合成课程助教。"
	tool := AgentKnowledgeTool()
	empty := AgentAssemblyDigest(system, nil)
	knowledge := AgentAssemblyDigest(system, []*Tool{tool})
	if empty != "8e7f7475c5d582dc3541a87a5bf8e289062c7cfa323844afc58bc816375ac666" || knowledge != "d2524d9016af1da57ac7b9a9222ba7271b1d441ea79683dd6edd2f5cc7e467ca" {
		t.Fatal("受托装配编码与已登记的合成向量不符")
	}
	tool.Description += " "
	other := AgentKnowledgeTool()
	if AgentAssemblyDigest(system+" ", nil) == empty || AgentAssemblyDigest(system, []*Tool{tool}) == knowledge ||
		AgentAssemblyDigest(system, []*Tool{tool, other}) == AgentAssemblyDigest(system, []*Tool{other, tool}) ||
		AgentAssemblyDigest(system, []*Tool{nil}) != "" {
		t.Fatal("系统、声明或顺序变化应使装配失效")
	}
}
