package tenanttoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
)

// 仅签发与验签服务持有。范围密钥独立于 Ed25519，不能用于签发凭证。
type scopeKey [sha256.Size]byte

// 固定用途与字段顺序，分别编码字节长度，避免不同的三元组拼接成相同输入。
func (k *scopeKey) encode(project, realm, tenantID string) string {
	mac := hmac.New(sha256.New, k[:])
	mac.Write([]byte("oipivot-tenant-validity/scope/v1"))
	var size [8]byte
	for _, field := range []string{project, realm, tenantID} {
		binary.BigEndian.PutUint64(size[:], uint64(len(field)))
		mac.Write(size[:])
		mac.Write([]byte(field))
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// CookieName 与凭证共用不透明范围，不对外暴露可离线枚举的无密钥摘要。
func (v *Verifier) CookieName(project, realm, tenantID string) string {
	return "__Host-oipivot-tv-" + v.scopeKey.encode(project, realm, tenantID)
}
