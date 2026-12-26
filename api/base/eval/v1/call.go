package eval

import (
	"crypto/sha256"
	"encoding/hex"
)

// CallDigest 绑定已受理的步骤和原单。只校验引用一致性，不能替代来源服务核账与授权。
func CallDigest(runKey, stepKey, callID string) string {
	digest := sha256.Sum256([]byte("eval.call.v1\x00" + runKey + "\x00" + stepKey + "\x00" + callID))
	return hex.EncodeToString(digest[:])
}
