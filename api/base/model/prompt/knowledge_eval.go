package prompt

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	modelv1 "github.com/zhixingdx/public/api/base/model/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// KnowledgeEvalPermitDigest 绑定同一租户和渠道下的实际委托、步骤、输入、接收方及微点上限。
// 生成输入取完整规范用户消息，向量和重排使用未加供应商前缀的检索输入。
func KnowledgeEvalPermitDigest(c *modelv1.InvocationContext, step, inputDigest, recipient string, capMicros int64) string {
	generation := c.GetAction() == "eval_generate" && step == "eval-1"
	retrieval := (c.GetAction() == "embedQuery" || c.GetAction() == "rerank") && step == c.Action
	if !c.GetKnowledgeEval() || c.ExperimentId == "" || c.ItemId == "" || c.BizId == "" || c.AuthorizationRevision == "" ||
		capMicros < 0 || len(inputDigest) != 64 || len(recipient) != 64 ||
		!generation && !retrieval {
		return ""
	}
	raw, err := json.Marshal([]any{"knowledge-eval-permit/v1", c, step, inputDigest, recipient, capMicros})
	if err != nil {
		return ""
	}
	return groundedDigest(string(raw))
}

// NewKnowledgeEvalPermit 仅在本步权限与实际输入复核通过后由受托调用者创建。每次最多二十秒，不延长条目截止。
func NewKnowledgeEvalPermit(c *modelv1.InvocationContext, step, inputDigest, recipient string, capMicros int64, now time.Time) (*modelv1.StepPermit, error) {
	revision := KnowledgeEvalPermitDigest(c, step, inputDigest, recipient, capMicros)
	if revision == "" || now.IsZero() {
		return nil, errors.New("知识实验的步骤、接收方或输入不完整")
	}
	var id [32]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	now = now.Truncate(time.Millisecond)
	return &modelv1.StepPermit{Id: hex.EncodeToString(id[:]), OperationId: "eval." + c.ItemId, Step: step, Action: c.Action, Purpose: "dispatch", AuthorizationRevision: revision, IssuedAt: timestamppb.New(now), ExpiresAt: timestamppb.New(now.Add(20 * time.Second))}, nil
}
