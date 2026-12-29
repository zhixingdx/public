package authaccess

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json/v2"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// Config 在启动时为一个固定的项目、目录和受众装配。TTL 为零时使用五分钟。
type Config struct {
	Issuer, Project, Audience, Directory string
	Domain                               identity.Domain
	TTL                                  time.Duration
}

type policy struct {
	Config
	domain string
}

// policy 校验签发与验证端共用的身份范围配置。
func (c Config) policy() (policy, error) {
	if c.TTL == 0 {
		c.TTL = 5 * time.Minute
	}
	u, err := url.Parse(c.Issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		len(c.Issuer) > 511 || strings.ContainsAny(c.Issuer, "?#") || u.String() != c.Issuer ||
		!identity.ValidID(c.Project) || !identity.ValidID(c.Directory) ||
		c.TTL < time.Second || c.TTL%time.Second != 0 {
		return policy{}, ErrConfig
	}
	if !meta.ValidWorkloadName(c.Audience) || !c.Domain.Valid() {
		return policy{}, ErrConfig
	}
	return policy{Config: c, domain: string(c.Domain.ActorType())}, nil
}

// Signer 只在 Auth 内持有当前签发私钥，多个请求可以并行使用。
type Signer struct {
	policy policy
	signer jose.Signer
}

// Verifier 只保留本地公钥快照，按 kid 选取且不发起网络请求。
type Verifier struct {
	policy policy
	keys   map[string]*ecdsa.PublicKey
}

var keyID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// signingKey 判定密钥是否可用于当前凭证签发。
func signingKey(k jose.JSONWebKey) bool {
	return k.Valid() && k.Use == "sig" && k.Algorithm == string(jose.ES256) && keyID.MatchString(k.KeyID)
}

// readKeys 仅在构造时读取受信的部署文件。错误不得含路径、文件内容或底层解析细节。
func readKeys(path string, dst any) error {
	const maxSize = 64 << 10
	f, err := os.Open(path)
	if err != nil {
		return ErrConfig
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	defer clear(data)
	if err != nil || len(data) > maxSize || json.Unmarshal(data, dst) != nil {
		return ErrConfig
	}
	return nil
}

// NewSigner 加载一个独立的 ES256 私有 JWK，禁止复用 OIDC、刷新或租期密钥。
func NewSigner(c Config, privateJWKFile string) (*Signer, error) {
	p, err := c.policy()
	var jwk jose.JSONWebKey
	if err != nil || readKeys(privateJWKFile, &jwk) != nil || !signingKey(jwk) {
		return nil, ErrConfig
	}
	priv, ok := jwk.Key.(*ecdsa.PrivateKey)
	if !ok || priv.Curve != elliptic.P256() {
		return nil, ErrConfig
	}
	// 用标准库核对部署文件中的公钥和私钥属于同一密钥对。
	raw, err := priv.Bytes()
	if err != nil {
		return nil, ErrConfig
	}
	defer clear(raw)
	checked, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil || !priv.Equal(checked) {
		return nil, ErrConfig
	}
	opts := (&jose.SignerOptions{}).WithType(tokenType).WithHeader("kid", jwk.KeyID)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: checked}, opts)
	if err != nil {
		return nil, ErrConfig
	}
	return &Signer{policy: p, signer: signer}, nil
}

// NewVerifier 从本地 JWKS 加载一把或多把不同的 ES256 公钥。轮换时整体重建。
func NewVerifier(c Config, publicJWKSFile string) (*Verifier, error) {
	p, err := c.policy()
	var jwks jose.JSONWebKeySet
	if err != nil || readKeys(publicJWKSFile, &jwks) != nil || len(jwks.Keys) == 0 {
		return nil, ErrConfig
	}
	keys := make(map[string]*ecdsa.PublicKey, len(jwks.Keys))
	seen := make(map[string]bool, len(jwks.Keys))
	for _, k := range jwks.Keys {
		pub, ok := k.Key.(*ecdsa.PublicKey)
		if !ok || !signingKey(k) || pub.Curve != elliptic.P256() || keys[k.KeyID] != nil {
			return nil, ErrConfig
		}
		raw, err := pub.Bytes()
		if err != nil || seen[string(raw)] {
			return nil, ErrConfig
		}
		seen[string(raw)] = true
		keys[k.KeyID] = pub
	}
	return &Verifier{policy: p, keys: keys}, nil
}
