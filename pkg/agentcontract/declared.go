package agentcontract

import "slices"

// DeclaredPath 仅核对启动配置中的合成题登记。停用操作不阻止服务启动、回收旧单。
// 发起试验、正式派发或交付结果须使用 Path 或 Evaluation 核验启用状态。
func DeclaredPath(contract, audience, path string) bool {
	return Active().declaredPath(contract, audience, path)
}

// declaredPath 检查声明路径，允许配置核验读取已停用的定义。
func (c *Catalog) declaredPath(contract, audience, path string) bool {
	e, ok := c.declaredEvaluation(contract)
	return ok && slices.Contains(e.Audience, audience) && slices.Contains(e.Paths, path)
}

// declaredEvaluation 从声明中定位对应评估规则以校验配置。
func (c *Catalog) declaredEvaluation(contract string) (Entry, bool) {
	if c == nil || contract == "" {
		return Entry{}, false
	}
	e, ok := c.entries[c.byResult[contract]]
	if !ok || !e.RequiresBinding() || e.Quality == "binding_proof_v1" {
		return Entry{}, false
	}
	return e.clone(), true
}
