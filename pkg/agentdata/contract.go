// Package agentdata 定义受托文本建议的技术档位、引用校验及题族摘要。业务的操作、提示与采纳规则由声明及原单持有方提供。
package agentdata

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

const (
	ProposalProfile = "proposal_v1"
	QAProfile       = "qa_v1"
)

// IsProfile 判断输入采用的业务配置档是否在支持范围内。
func IsProfile(s string) bool { return s == ProposalProfile || s == QAProfile }

// digest 给规范化输入生成内容标识供后续比对。
func digest(fields ...any) string {
	b, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(b)
	return hex.EncodeToString(hash[:])
}
