// Package route 定义检索服务与评测服务共同复算的同源检索回执。
package route

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Hit 仅保留实际返回的文档号和节点号组成的位置、节点内码点区间。
type Hit struct {
	Node                     string
	ExcerptStart, ExcerptEnd int32
}

// Observation 哈希核验用的有界投影。完整候选内容不出知识库，前窗和全排列可供复算。
type Observation struct {
	SourceDigest, IndexDigest, FusionDigest, QueryDigest, CandidateDigest string
	CandidateCount, Depth                                                 uint32
	BeforeNodes                                                           []string
	Order                                                                 []uint32
	Truncated                                                             bool
	Hits                                                                  []Hit
}

// ReceiptDigest 同时绑定实际实验、运行、目标、重排前窗口和重排后的交付排序。
// 只对已经校验的事实编码。空列表在协议编解码前后同义，不能因还原为 nil 造成假漂移。
func ReceiptDigest(experimentID, itemID, rootRunID, targetDigest string, o Observation) string {
	if len(o.BeforeNodes) == 0 {
		o.BeforeNodes = nil
	}
	if len(o.Order) == 0 {
		o.Order = nil
	}
	if len(o.Hits) == 0 {
		o.Hits = nil
	}
	raw, err := json.Marshal([]any{"knowledge-route-receipt/v1", experimentID, itemID, rootRunID, targetDigest, o})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
