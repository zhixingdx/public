package ann

// ResourceInteractionConfig 在稳定资源上声明本地互动。Action 用于统计的业务对象类型。
type ResourceInteractionConfig struct {
	Action         string
	Operations     []InteractionOperation
	Manage, Portal *InteractionEndpoint
	BatchGetMethod string
}

// InteractionOperation 指定独立操作或互斥组，计数与对外授权分别配置。
type InteractionOperation struct {
	Code, ExclusiveGroup string
	Counter, ServerOnly  bool
	Methods              *InteractionMethodNames
}

// InteractionMethodNames 只覆盖 RPC 名称，不改变数据键和路由。
type InteractionMethodNames struct {
	Add, Del, Has, BatchHas, List, BatchAdd, BatchDel string
}

// InteractionEndpoint 限定当前端可执行和可读操作及其列表。
type InteractionEndpoint struct {
	Allow, ReadOnly, MyLists, BatchWrites []string
	Read                                  string
	// DomainRead 使用资源自己的授权查询和安全投影，列表消息由该服务提供。
	ListRequest, ListReply, MessageFile string
	StaffAcrossTenants                  bool
}

const (
	InteractionPublishedRead  = "published"
	InteractionAccessibleRead = "accessible"
	InteractionDomainRead     = "domain"
)

// ResourceInteractionStorage 标记仅允许专用仓储访问的配套关系表。
type ResourceInteractionStorage struct{ Target, Field string }

func (ResourceInteractionStorage) Name() string { return "ResourceInteractionStorage" }
