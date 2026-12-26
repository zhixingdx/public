package projectproposal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// 业务操作仍是手选资料的单轮 v1。评测契约兼作同一用途的模型输出协议标识。
const (
	ProgressAction   = "draftProgress"
	QAAction         = "askProject"
	ProgressContract = "project-progress-v2"
	QAContract       = "project-qa-v1"
)

// Contract 根据已核准的正式操作选择唯一协议。拆解计划走自己的结构，不参与这里的评测。
func Contract(action string) string {
	switch action {
	case ProgressAction:
		return ProgressContract
	case QAAction:
		return QAContract
	default:
		return ""
	}
}

// Action 从受信题版或运行计划还原操作，不能按问题是否为空推测用途。
func Action(contract string) string {
	switch contract {
	case ProgressContract:
		return ProgressAction
	case QAContract:
		return QAAction
	default:
		return ""
	}
}

// Operation 返回与已发布 Agent 能力对应的完整业务操作标识。
func Operation(contract string) string {
	if action := Action(contract); action != "" {
		return "shared-project/" + action + "/v1"
	}
	return ""
}

// Supports 只描述可支持的组合。具体版本、跨单位资格和资料访问仍需业务服务逐次授权。
func Supports(contract, audience string) bool {
	switch contract {
	case ProgressContract:
		return audience == "staff"
	case QAContract:
		return audience == "staff" || audience == "member"
	default:
		return false
	}
}

func digest(fields ...any) string {
	b, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}
