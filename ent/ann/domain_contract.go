package ann

// DomainContract 选择领域表的公开方法。默认不开放管理操作。
// 本人、可见、恢复、审批和互动直接复用 Table 的显式授权，不在这里重复列出。
type DomainContract struct {
	// Singular 默认使用实体名。Plural 默认在 Singular 后加 s，不规则复数须显式提供。
	Singular, Plural string
	// Platform 仅用于 base 平台端，Tenant 在 base 取会话租户，在 shared 对应员工治理。
	Platform, Tenant DomainMethods
	// PlatformGlobal 对项目级表免除目标租户参数。平台员工仍须通过逐方法 IAM 授权。
	PlatformGlobal bool
	// PlatformCrossTenantRead 仅允许平台 IAM 授权的查询跨租户，写入仍须指定目标租户。
	PlatformCrossTenantRead bool
	// GetByBizCall 按完整业务键读取本租户记录，工作负载准入由接收端配置。
	GetByBizCall bool
	// 内网目录读取只复用已选的平台详情、租户行查询和层级明文读取。
	InternalGet, InternalQueryRows, SensitiveReads bool
	// InternalPublished 在内网复用当前发布版查询，不暴露草稿、治理或互动入口。
	InternalPublished bool
	// MemberVisibleLogin 要求成员可见读取携带已核验的本站成员身份。
	MemberVisibleLogin bool
	// InternalVisibleList 开放员工可见列表，InternalMy 按 MyProjection.HTTPAPI 选择本人读取投影。
	// 仅用于共享服务受信来源，服务端仍须核验来源租户及代理员工。
	InternalVisibleList bool
	InternalMy          []string
	// InternalApproval 只生成 Approval.Delegated 选中的本人审批方法。
	InternalApproval bool
	// ApprovalSubject 用于送审对象与申请分属两个资源的复合键业务。默认仍按单资源 ID 绑定。
	ApprovalSubject string
	// InternalMetadata 仅生成已配置的空间元数据 RPC，读写范围由 ResourceMetadata 控制。
	InternalMetadata bool
	// LookupBy 指定可见范围唯一查找的字段名，例如 Name。
	LookupBy string
	// My 仅说明已有本人写入的业务语义，不开启任何受众。
	My DomainOwnerCommands
	// RelatedList 描述本人额外的父级列表，如发布方收到的意向。
	RelatedList *DomainRelatedList
	// InteractionLists 仅为需特殊词形的互动列表指定集合限定词。
	InteractionLists map[string]string
}

func (DomainContract) Name() string { return "DomainContract" }

// DomainMethods 以外部调用方所见的语义选择员工治理操作。
// Update 是 PATCH 允许修改的顶层 Proto 字段，非空时启用。仅启停的表使用 SetEnabled。
// BatchCreate 与单条创建独立授权。BatchUpdate 复用 Update 白名单，每条记录分别提供更新掩码。
// Drafts 表示完整的草稿生命周期，需要对应表的 VersionedResource 配置。
type DomainMethods struct {
	// Clearable 只允许清空 Update 中的可空字段。自动编辑模型要求 Nillable，手写模型须提供对应的 clear_<field> 标记。
	Clearable []string
	// RequireRevision 将正整数 expected_revision 作为更新前置条件，禁止作为可写字段。仅用于带乐观锁的领域编辑请求。
	RequireRevision bool
	// Current 读取基础服务员工端的当前发布版本。匿名读取须同时声明 PortalCurrentNoAuth。
	Current bool
	// Tree 在已有树结构的资源上开放员工树查询。
	Tree bool
	// UpdateVersionMetadata 单独允许基础服务平台端或共享服务员工端按掩码更新版本元数据，字段仅来自 MutableMetadataFields。
	UpdateVersionMetadata bool
	// Restore 仅适用于 base 租户端的删除归档表，平台端及 shared 管理端沿用 ManageRestore。
	Restore bool
	// ListAll 仅对已有全量投影的表开放，与分页列表分别授权。
	ListAll bool
	// GetLoginOnly 仅在 base 租户端以登录取代 Get 的操作授权，仍按会话租户读取。
	GetLoginOnly                                              bool
	BatchCreate, BatchUpdate                                  bool
	Create, Get, BatchGet, FindUnique, QueryRows, Count, List bool
	Update                                                    []string
	Enable, Disable, Delete, SetEnabled                       bool
	Drafts                                                    bool
}

type DomainOwnerCommands struct {
	Create, Update, Delete DomainCommand
}

// DomainCommand 仅用于偏离标准资源方法的业务动作。
// 创建子资源指定父集合和相对集合。对本人记录的操作指定 Action，默认定位单条。
// Method 留空时按动词、本人范围和资源名生成。
type DomainCommand struct {
	Method, Label      string
	Parent, Collection string
	Action             string
	OnCollection       bool
}

type DomainRelatedList struct {
	Projection, Parent, Qualifier string
}
