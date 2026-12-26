package ann

import (
	"bytes"
	"encoding/json"
	"fmt"
)

const (
	ApprovalAutoApply   = "automatic"
	ApprovalManualApply = "manual"
	ApprovalSubmit      = "submit"
	ApprovalWithdraw    = "withdraw"
	ApprovalStatus      = "status"
	ApprovalStaff       = "staff"
	ApprovalMember      = "member"
	ApprovalMixed       = "staffOrMember"
	ApprovalSelf        = "self"
	ApprovalManaged     = "managed"
)

// ApprovalConfig 只描述来源业务动作。租户发布的流程、任务和角色不进入生成产物。
type ApprovalConfig struct {
	Action, ProcessCode, MaterialVersion, ApplyMode string
	IndependentReview, Callback                     bool
	Protected                                       []string
	Applicant                                       ApprovalApplicant
	BusinessID                                      string
	// InternalFields 为版本主表上不参与复制和版本写入的业务字段。
	InternalFields []string
	Usecase        string
	Manage, Portal []ApprovalMethod
	// Delegated 仅列出允许可信行业服务代理的员工本人 RPC。调用方仍由服务端白名单约束。
	Delegated []string
}

// ApprovalApplicant 固定端显式指定账号类型，双端同时绑定租户、类型和账号字段。
type ApprovalApplicant struct {
	Kind, TenantField, TypeField, IDField string
}

type ApprovalMethod struct {
	Name, Kind, Scope, Request, Reply string
}

// UnmarshalJSON 拒绝旧的 Self、Source 或拼写错误，避免降级为默认治理权限。
func (a *ApprovalConfig) UnmarshalJSON(data []byte) error {
	type config ApprovalConfig
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode((*config)(a)); err != nil {
		return fmt.Errorf("审批动作 %s 配置错误: %w", a.Action, err)
	}
	return nil
}
