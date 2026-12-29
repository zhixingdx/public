package ann

// ResourceField 在服务声明的标准资源中显式开放一列，默认只读。未标注的业务列保持关闭。
// 表字段号取自同列 Field.PbIndex。共享 mixin 的服务内编号可由 ResourceFields 单独指定。
type ResourceField struct {
	Number int
	// Write 允许创建和更新，启停字段只用于创建。WriteOnly 允许输入但永不进入响应。
	Write     bool
	WriteOnly bool
	// Search 是查询消息的字段号（从 5 开始），是否模糊查询取决于 Field.Query.Like。
	Search int
	// Optional 为响应增加显式存在性；自定义 JSON 集合通过 Type 声明公开的消息类型。
	Optional bool
	Type     string
	// Computed 只暴露由手写投影提供的计算字段，不复制源列。
	Computed string
}

func (ResourceField) Name() string { return "ResourceField" }

// ResourceFields 按 Ent 字段名选择当前表要开放的共享 mixin 列，不修改共享定义。
type ResourceFields map[string]ResourceField

func (ResourceFields) Name() string { return "ResourceFields" }
