// Package aireminder 定义 AI 负责人提醒的任务来源协议。任务不携带正文、理由或任意链接。
package aireminder

import (
	"math"
	"regexp"
	"strconv"

	common "github.com/zhixingdx/public/api/apicommon/v1"
	ai "github.com/zhixingdx/public/api/shared/ai/v1"
	pb "github.com/zhixingdx/public/api/shared/task/v1"
)

const (
	Service           = "shared-ai"
	BindingExpiring   = "binding_expiring"
	BindingInvalid    = "binding_invalid"
	BindingDependency = "binding_dependency"
	BindingBudget     = "binding_budget"
	RunBudget         = "run_budget"
	RunSettlement     = "run_settlement"
	EvalBudget        = "eval_budget"
	EvalSettlement    = "eval_settlement"
)

var objectID = regexp.MustCompile("^[A-Za-z0-9_-]{1,15}$")

// Permission 只返回用于查看本条业务对象的原有员工权限。
func Permission(action string) string {
	switch action {
	case BindingExpiring, BindingInvalid, BindingDependency, BindingBudget:
		return ai.OperationSharedAiManagePlusQueryAgentBindings
	case RunBudget, RunSettlement:
		return ai.OperationSharedAiManagePlusGetRun
	case EvalBudget, EvalSettlement:
		return ai.OperationSharedAiManagePlusGetEvalBatch
	}
	return ""
}

func Key(action, id string) *pb.SourceKey {
	return &pb.SourceKey{Call: &common.BizCall{Service: Service, Action: action, BizId: id}, ResponsibilityID: "owner"}
}

func ValidKey(k *pb.SourceKey) bool {
	c := k.GetCall()
	return c.GetService() == Service && Permission(c.Action) != "" && objectID.MatchString(c.BizId) &&
		k.ResponsibilityID == "owner" && k.Generation >= 0 && k.Generation <= math.MaxInt64/2
}

// Todo 每轮只允许一次开启及一次收尾。修订由已核验的轮次和状态确定，重送仍是同一事件。
func Todo(key *pb.SourceKey, tenant, staff string, generation int64, status string, dueAt int64) *pb.SourceTodo {
	k := Key(key.GetCall().GetAction(), key.GetCall().GetBizId())
	k.Generation = generation
	if !ValidKey(k) || generation < 1 {
		return nil
	}
	rev := 2 * generation
	switch status {
	case "pending":
		if dueAt < 0 || (k.Call.Action == EvalBudget || k.Call.Action == EvalSettlement || k.Call.Action == RunBudget) && dueAt == 0 {
			return nil
		}
		rev--
	case "unneeded", "revoked":
		dueAt = 0
	default:
		return nil
	}
	return &pb.SourceTodo{Key: k, Status: status, DueAt: dueAt, SourceRevision: rev, EventID: status + "-" + strconv.FormatInt(generation, 10), VersionID: "v1", Recipient: &pb.Account{TenantID: tenant, Type: "staff", Id: staff}}
}

// ValidReceipt 限定上一代回执的状态与修订，拒绝用未知回执推导下一轮。
func ValidReceipt(r *pb.SourceReceipt) bool {
	if r == nil {
		return false
	}
	if r.Missing {
		return r.TaskID == "" && r.EventID == "" && r.Generation == 0 && r.SourceRevision == 0 && r.Status == ""
	}
	n := r.Generation
	if n < 1 || n > math.MaxInt64/2 || r.TaskID == "" || r.EventID != r.Status+"-"+strconv.FormatInt(n, 10) {
		return false
	}
	return r.Status == "pending" && r.SourceRevision == 2*n-1 || (r.Status == "unneeded" || r.Status == "revoked") && r.SourceRevision == 2*n
}
