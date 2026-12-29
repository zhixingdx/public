package prompt

import (
	"encoding/hex"
	"strings"

	modelv1 "github.com/zhixingdx/public/api/base/model/v1"
	"google.golang.org/protobuf/proto"
)

// StepPermitDigest 绑定步骤的完整请求和本次实际接收方。短期许可与传输期限独立核验，
// 不参与内容摘要。调用方和模型端分别计算，不能用步骤号或上一轮凭据代替。
func StepPermitDigest(q *modelv1.GenerateRequest, recipientDigest string) string {
	if q == nil || len(recipientDigest) != 64 || strings.ToLower(recipientDigest) != recipientDigest {
		return ""
	}
	if _, err := hex.DecodeString(recipientDigest); err != nil {
		return ""
	}
	stable := proto.CloneOf(q)
	stable.Permit, stable.DeadlineAt = nil, nil
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(stable)
	if err != nil {
		return ""
	}
	return groundedDigest("step-permit-v1\x00" + recipientDigest + "\x00" + string(raw))
}

// LivePayloadDigest 绑定单次模型可见的逐字消息和生成选项。凭据、命令及报价另由 StepPermitDigest 绑定。
func LivePayloadDigest(q *modelv1.GenerateRequest) string {
	if q == nil {
		return ""
	}
	p := &modelv1.GenerateRequest{Messages: q.Messages, Tools: q.Tools, OutputSchema: q.OutputSchema, MaxOutputTokens: q.MaxOutputTokens, Temperature: q.Temperature}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(p)
	if err != nil {
		return ""
	}
	return groundedDigest("live-step-v1\x00" + string(raw))
}
