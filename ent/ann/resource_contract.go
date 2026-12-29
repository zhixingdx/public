package ann

// ResourceContract 是标准资源的受众授权清单。字段准入、归档和缓存均不会隐式开启方法。
// Singular 默认取 Ent 实体名，Plural 默认在单数后加 s，不规则复数请显式指定。
// Label 是公开动作的中文对象名，默认采用 TableName。
type ResourceContract struct {
	Singular, Plural, Label string
	Platform, Tenant        ResourceMethods
	Internal                ResourceInternal
}

func (ResourceContract) Name() string { return "ResourceContract" }

// ResourceMethods 按动作逐项开放，零值全部关闭。标准 Tenant 仅可选择 Get、QueryRows 和 List。
type ResourceMethods struct {
	// Clearable 指定允许通过更新掩码清为 NULL 的可写、可空标量，使用公开字段名。
	Clearable                             []string
	Create, Update, Enable, Disable       bool
	Delete, Restore, Get, QueryRows, List bool
}

// ResourceInternal 只选择对内提供的只读方法。租户来自可信调用上下文，工作负载准入由接收端配置。
type ResourceInternal struct {
	Get, QueryRows, List bool
}
