// Package tenanttoken 只证明指定租户在签发时享有服务期限，不授予任何用户身份或权限。
package tenanttoken

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"strings"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	// Lifetime 是无状态凭证的最长期限，单位为秒。
	Lifetime  = 600
	issuer    = "base-subscription"
	audience  = "tenant-business"
	tokenType = "oipivot-tenant-validity+jwt"
)

var (
	ErrInvalid = errors.New("租户凭证无效")
	ErrExpired = errors.New("租户凭证已过期")
)

type Claims struct {
	Issuer    string `json:"iss"`
	Audience  string `json:"aud"`
	Scope     string `json:"scope"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
	Revision  uint64 `json:"rev,string"` // 签发时的修订，供客户端处理乱序响应。验签不回查当前修订。
}

func keyID(key ed25519.PublicKey) string {
	d := sha256.Sum256(key)
	return base64.RawURLEncoding.EncodeToString(d[:])
}

type Signer struct {
	signer   jose.Signer
	scopeKey scopeKey
}

// decodeBundle 只在启动时解析一份凭据。公钥可并列轮换，范围密钥必须独立提供且唯一。
func decodeBundle(raw, keyType string) ([][]byte, scopeKey, error) {
	var keys [][]byte
	var scope scopeKey
	for data := bytes.TrimSpace([]byte(raw)); len(data) > 0; {
		block, rest := pem.Decode(data)
		// pem.Decode 会跳过无效前缀甚至损坏的块，部署配置必须完整解析。
		begin := []byte("-----BEGIN ")
		if block == nil || len(block.Headers) != 0 || !bytes.HasPrefix(data, begin) || bytes.Count(data[:len(data)-len(rest)], begin) != 1 {
			return nil, scopeKey{}, errors.New("租户凭据 PEM 格式错误")
		}
		switch block.Type {
		case keyType:
			keys = append(keys, block.Bytes)
		case "OIPIVOT TENANT SCOPE KEY":
			if scope != (scopeKey{}) || len(block.Bytes) != len(scope) || scopeKey(block.Bytes) == (scopeKey{}) {
				return nil, scopeKey{}, errors.New("租户凭据需要唯一的 32 字节非零范围密钥")
			}
			scope = scopeKey(block.Bytes)
		default:
			return nil, scopeKey{}, errors.New("租户凭据包含不允许的 PEM 块")
		}
		data = bytes.TrimSpace(rest)
	}
	if len(keys) == 0 || scope == (scopeKey{}) {
		return nil, scopeKey{}, errors.New("租户凭据缺少签发或验签密钥、范围密钥")
	}
	return keys, scope, nil
}

// LoadSigner 仅供订阅服务加载签发凭据，包含一把 PKCS#8 Ed25519 私钥和范围密钥。
func LoadSigner(raw string) (*Signer, error) {
	keys, scope, err := decodeBundle(raw, "PRIVATE KEY")
	if err != nil {
		return nil, err
	}
	if len(keys) != 1 {
		return nil, errors.New("订阅签发只允许一把私钥")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keys[0])
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("订阅签发需要 PKCS#8 Ed25519 私钥")
	}
	pub := key.Public().(ed25519.PublicKey)
	if hmac.Equal(scope[:], key.Seed()) || hmac.Equal(scope[:], pub) {
		return nil, errors.New("范围密钥必须独立于签发密钥")
	}
	opts := new(jose.SignerOptions).WithType(tokenType).WithHeader("kid", keyID(pub))
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: key}, opts)
	if err != nil {
		return nil, errors.New("订阅签发器初始化失败")
	}
	return &Signer{signer: signer, scopeKey: scope}, nil
}

// Sign 只接受订阅权威状态。endExclusive 为零仅用于显式豁免。ttlSeconds 未指定时使用最长时限。
func (s *Signer) Sign(project, realm, tenantID string, now, endExclusive int64, revision uint64, ttlSeconds uint32) (string, error) {
	if s == nil || s.signer == nil || project == "" || realm == "" || tenantID == "" || now <= 0 || ttlSeconds > Lifetime {
		return "", ErrInvalid
	}
	if ttlSeconds == 0 {
		ttlSeconds = Lifetime
	}
	until := now + int64(ttlSeconds)
	if endExclusive != 0 {
		until = min(until, endExclusive)
	}
	if until <= now {
		return "", ErrExpired
	}
	return jwt.Signed(s.signer).Claims(Claims{
		Issuer: issuer, Audience: audience, Scope: s.scopeKey.encode(project, realm, tenantID),
		IssuedAt: now, ExpiresAt: until, Revision: revision,
	}).Serialize()
}

// Verifier 的密钥在初始化后只读。换钥时整体重新加载。每次都对完整签名和范围进行验证，不保留验签结果。
type Verifier struct {
	keys     map[string]ed25519.PublicKey
	scopeKey scopeKey
}

// LoadVerifier 加载验签凭据，包含范围密钥和一把或多把用于轮换的 PKIX Ed25519 公钥。
func LoadVerifier(raw string) (*Verifier, error) {
	blocks, scope, err := decodeBundle(raw, "PUBLIC KEY")
	if err != nil {
		return nil, err
	}
	keys := make(map[string]ed25519.PublicKey, len(blocks))
	for _, der := range blocks {
		parsed, err := x509.ParsePKIXPublicKey(der)
		pub, ok := parsed.(ed25519.PublicKey)
		if err != nil || !ok {
			return nil, errors.New("订阅验签需要 PKIX Ed25519 公钥")
		}
		if hmac.Equal(scope[:], pub) {
			return nil, errors.New("范围密钥必须独立于验签公钥")
		}
		id := keyID(pub)
		if _, found := keys[id]; found {
			return nil, errors.New("订阅验签公钥重复")
		}
		keys[id] = pub
	}
	return &Verifier{keys: keys, scopeKey: scope}, nil
}

// Verify 先认证凭证归属再区分自然过期，跨租户、损坏的旧票不能触发自动补签。
func (v *Verifier) Verify(raw, project, realm, tenantID string, now int64) (Claims, error) {
	if v == nil || raw == "" || len(raw) > 3072 || project == "" || realm == "" || tenantID == "" {
		return Claims{}, ErrInvalid
	}
	c, err := v.verifySignature(raw)
	if err != nil || c.IssuedAt > now || !hmac.Equal([]byte(c.Scope), []byte(v.scopeKey.encode(project, realm, tenantID))) {
		return Claims{}, ErrInvalid
	}
	if now >= c.ExpiresAt {
		return Claims{}, ErrExpired
	}
	return c, nil
}

func (v *Verifier) verifySignature(raw string) (Claims, error) {
	if strings.Count(raw, ".") != 2 || strings.ContainsAny(raw, " \r\n\t,") {
		return Claims{}, ErrInvalid
	}
	t, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil || len(t.Headers) != 1 || t.Headers[0].ExtraHeaders[jose.HeaderType] != tokenType {
		return Claims{}, ErrInvalid
	}
	key, ok := v.keys[t.Headers[0].KeyID]
	var c Claims
	if !ok || t.Claims(key, &c) != nil || c.Issuer != issuer || c.Audience != audience || c.IssuedAt <= 0 || c.ExpiresAt <= c.IssuedAt || c.ExpiresAt-c.IssuedAt > Lifetime {
		return Claims{}, ErrInvalid
	}
	return c, nil
}
