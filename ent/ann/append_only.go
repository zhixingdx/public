package ann

// AppendOnly 声明仅可追加的账本。更新和删除在 Ent 客户端拒绝，仓储只提供新增与查询。
type AppendOnly struct{}

func (AppendOnly) Name() string { return "AppendOnly" }
