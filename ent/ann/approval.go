package ann

const (
	ApprovalAutoApply   = "automatic"
	ApprovalManualApply = "manual"
	ApprovalSubmit      = "submit"
	ApprovalWithdraw    = "withdraw"
	ApprovalStatus      = "status"
)

// ApprovalConfig 在本地业务记录上绑定一个审批动作。受保护的资源必须关闭标准写入口。
type ApprovalConfig struct {
	Action, ProcessCode, ApplyMode string
	IndependentReview, Callback    bool
	Protected                      []string
	// Applicant 和 BusinessID 是 Ent 字段名，默认 creatorByStaff 和 id。
	Applicant, BusinessID string
	// InternalFields 在版本主表上额外保留的内部审批字段，不进入任何版本输入。
	InternalFields []string
	// Usecase 是 ManagePlus 用例上的领域接口，需提供 Submit、Publication。
	Usecase string
	Methods []ApprovalMethod
}

// ApprovalMethod 指向已声明的 ManagePlus 消息与 RPC。仅本人方法可显式开放给行业来源。
type ApprovalMethod struct {
	Name, Kind, Request, Reply string
	Self, Source               bool
}
