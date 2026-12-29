// Package authaccess 签发和本地验证第一方短期访问 JWT。调用方另行核对会话撤销、
// 主体版本和业务准入。此包不处理 OIDC、外部 OAuth、租期凭证或刷新引用。
package authaccess

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/zhixingdx/public/pkg/identity"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

const (
	tokenType = "pivot-access+jwt"
	purpose   = "first_party_access"
)

var (
	ErrConfig  = errors.New("第一方访问凭据配置无效")
	ErrInvalid = errors.New("第一方访问凭据无效")
	ErrExpired = errors.New("第一方访问凭据已过期")
)

// Session 是 Auth 事务确认的同一次会话快照。ExpiresAt 为会话族的绝对截止。
type Session struct {
	SubjectID, AccountID, TenantID, FamilyID string
	Directory, Domain, AuthenticationMethod  string
	Generation, SubjectVersion               uint64
	AuthenticatedAt, ExpiresAt               time.Time
}

// Claims 是本地验签通过的身份快照。ExpiresAt 是访问凭据截止，SessionExpiresAt 是会话绝对截止。
type Claims struct {
	Issuer, Project, Audience, TokenID                     string
	SubjectID, AccountID, TenantID, FamilyID               string
	Directory, Domain, AuthenticationMethod                string
	AMR                                                    []string
	Generation, SubjectVersion                             uint64
	AuthenticatedAt, IssuedAt, ExpiresAt, SessionExpiresAt time.Time
}

// 代次和主体版本使用十进制字符串，以免使用 JSON 数字的客户端损失高位精度。
type payload struct {
	Issuer           string   `json:"iss"`
	Audience         string   `json:"aud"`
	Purpose          string   `json:"purpose"`
	Project          string   `json:"project"`
	Directory        string   `json:"directory"`
	Domain           string   `json:"domain"`
	SubjectID        string   `json:"sub"`
	AccountID        string   `json:"account_id"`
	TenantID         *string  `json:"tenant_id"`
	Generation       uint64   `json:"generation,string"`
	SubjectVersion   uint64   `json:"subject_version,string"`
	FamilyID         string   `json:"sid"`
	TokenID          string   `json:"jti"`
	DeviceHash       string   `json:"device_hash"`
	AMR              []string `json:"amr"`
	AuthenticatedAt  int64    `json:"auth_time"`
	IssuedAt         int64    `json:"iat"`
	ExpiresAt        int64    `json:"exp"`
	SessionExpiresAt int64    `json:"session_exp"`
}

// 只表述实际完成的认证。通行密钥不推断硬件或生物特征，恢复码不等于 TOTP。
var methods = map[string][]string{
	"password": {"pwd"}, "totp": {"pwd", "otp"}, "recovery": {"pwd", "recovery"},
	"passkey": {"passkey"}, "sms": {"sms"}, "email": {"email"}, "federated": {"federated"},
	"passport":           {"passport"},
	"sms_totp":           {"sms", "otp"},
	"sms_recovery":       {"sms", "recovery"},
	"email_totp":         {"email", "otp"},
	"email_recovery":     {"email", "recovery"},
	"passport_totp":      {"passport", "otp"},
	"passport_recovery":  {"passport", "recovery"},
	"federated_totp":     {"federated", "otp"},
	"federated_recovery": {"federated", "recovery"},
}

// method 读取凭证中用于标识认证方式的字段。
func (x payload) method() string {
	for method, amr := range methods {
		if slices.Equal(x.AMR, amr) {
			return method
		}
	}
	return ""
}

var devicePattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

// digest 以设备标识摘要核对登录绑定，避免直接存入原值。
func digest(deviceID string) string {
	sum := sha256.Sum256([]byte(deviceID))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// validUUID 要求会话标识使用规范的 UUID 表示。
func validUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.Variant() == uuid.RFC4122 && id.String() == value
}

// check 联合验证签发范围、登录方式和凭证期限。
func (p policy) check(x payload, now time.Time) error {
	if x.Issuer != p.Issuer || x.Audience != p.Audience || x.Project != p.Project ||
		x.Purpose != purpose || x.Directory != p.Directory || x.Domain != p.domain ||
		!identity.ValidID(x.SubjectID) || !identity.ValidID(x.AccountID) ||
		x.TenantID == nil || x.Generation == 0 || x.SubjectVersion == 0 ||
		!validUUID(x.FamilyID) || !validUUID(x.TokenID) || x.method() == "" {
		return ErrInvalid
	}
	if p.domain == string(identity.ActorTypeUser) {
		if *x.TenantID != "" {
			return ErrInvalid
		}
	} else if !meta.ValidTenantID(*x.TenantID) {
		return ErrInvalid
	}
	if x.AuthenticatedAt <= 0 || x.AuthenticatedAt > x.IssuedAt || x.IssuedAt > now.Unix() ||
		x.ExpiresAt <= x.IssuedAt || x.ExpiresAt-x.IssuedAt > int64(p.TTL/time.Second) || x.ExpiresAt > x.SessionExpiresAt {
		return ErrInvalid
	}
	if now.Unix() >= x.ExpiresAt {
		return ErrExpired
	}
	return nil
}

// Sign 为已提交的会话签发短期访问凭据，返回令牌和向下取整到秒的实际到期时间。
func (s *Signer) Sign(in Session, deviceID string, now time.Time) (string, time.Time, error) {
	if s == nil || s.signer == nil {
		return "", time.Time{}, ErrConfig
	}
	if !devicePattern.MatchString(deviceID) || in.AuthenticatedAt.After(now) {
		return "", time.Time{}, ErrInvalid
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return "", time.Time{}, ErrConfig
	}
	p := s.policy
	x := payload{
		Issuer: p.Issuer, Audience: p.Audience, Purpose: purpose, Project: p.Project, Directory: in.Directory, Domain: in.Domain,
		SubjectID: in.SubjectID, AccountID: in.AccountID, TenantID: &in.TenantID, Generation: in.Generation, SubjectVersion: in.SubjectVersion,
		FamilyID: in.FamilyID, TokenID: id.String(), DeviceHash: digest(deviceID), AMR: methods[in.AuthenticationMethod],
		AuthenticatedAt: in.AuthenticatedAt.Unix(), IssuedAt: now.Unix(), SessionExpiresAt: in.ExpiresAt.Unix(),
		ExpiresAt: min(now.Add(p.TTL).Unix(), in.ExpiresAt.Unix()),
	}
	if err := p.check(x, now); err != nil {
		return "", time.Time{}, err
	}
	data, err := json.Marshal(x)
	if err != nil {
		return "", time.Time{}, ErrInvalid
	}
	sig, err := s.signer.Sign(data)
	if err != nil {
		return "", time.Time{}, ErrConfig
	}
	token, err := sig.CompactSerialize()
	if err != nil {
		return "", time.Time{}, ErrConfig
	}
	return token, time.Unix(x.ExpiresAt, 0).UTC(), nil
}

// Verify 仅从本地快照选择公钥，先验签再读取声明，不保存令牌或设备明文。
func (v *Verifier) Verify(token, deviceID string, now time.Time) (Claims, error) {
	if v == nil || len(v.keys) == 0 {
		return Claims{}, ErrConfig
	}
	if len(token) > 8192 || strings.ContainsAny(token, " \r\n\t") || !devicePattern.MatchString(deviceID) {
		return Claims{}, ErrInvalid
	}
	msg, err := jose.ParseSignedCompact(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(msg.Signatures) != 1 {
		return Claims{}, ErrInvalid
	}
	h := msg.Signatures[0].Protected
	key := v.keys[h.KeyID]
	if key == nil || h.JSONWebKey != nil || h.Nonce != "" || len(h.ExtraHeaders) != 1 || h.ExtraHeaders[jose.HeaderType] != tokenType {
		return Claims{}, ErrInvalid
	}
	raw, err := msg.Verify(key)
	if err != nil {
		return Claims{}, ErrInvalid
	}
	var x payload
	if json.Unmarshal(raw, &x, json.RejectUnknownMembers(true)) != nil ||
		subtle.ConstantTimeCompare([]byte(x.DeviceHash), []byte(digest(deviceID))) != 1 {
		return Claims{}, ErrInvalid
	}
	if err := v.policy.check(x, now); err != nil {
		return Claims{}, err
	}
	return Claims{
		Issuer: x.Issuer, Audience: x.Audience, Project: x.Project, Directory: x.Directory, Domain: x.Domain,
		SubjectID: x.SubjectID, AccountID: x.AccountID, TenantID: *x.TenantID, Generation: x.Generation, SubjectVersion: x.SubjectVersion,
		FamilyID: x.FamilyID, TokenID: x.TokenID, AuthenticationMethod: x.method(), AMR: x.AMR,
		AuthenticatedAt: time.Unix(x.AuthenticatedAt, 0).UTC(), IssuedAt: time.Unix(x.IssuedAt, 0).UTC(),
		ExpiresAt: time.Unix(x.ExpiresAt, 0).UTC(), SessionExpiresAt: time.Unix(x.SessionExpiresAt, 0).UTC(),
	}, nil
}
