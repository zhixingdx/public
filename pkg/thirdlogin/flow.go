package thirdlogin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"golang.org/x/oauth2"
)

// Tickets 必须按服务隔离键空间，Take 必须原子读取并删除记录。
type Tickets interface {
	PutEphemeralTicket(context.Context, string, string, time.Duration) error
	TakeEphemeralTicket(context.Context, string) (string, error)
}

// Context 是发起时由服务端确定的授权范围。DeviceID 为本地设备标识，ClientID 为外部应用标识。
type Context struct {
	Domain   string
	TenantID string
	Realm    string
	Provider string
	ClientID string
	Issuer   string
	DeviceID string
	Purpose  string
	ActorID  string
}

// Attempt 只保存在短期服务端存储中。Verifier 和 Nonce 禁止写入日志或返回浏览器。
type Attempt struct {
	Context
	RedirectURI string
	Verifier    string
	Nonce       string
}

var ErrState = errors.New("第三方登录授权记录无效或已过期")

// randomID 为一次第三方登录申请生成独立随机标识。
func randomID() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// valid 核对登录与绑定操作所要求的账号上下文。
func (c Context) valid() bool {
	if c.Realm == "" || c.DeviceID == "" || c.ClientID == "" || c.Provider == "" {
		return false
	}
	validActor := c.Purpose == "login" && c.ActorID == "" || c.Purpose == "bind" && c.ActorID != ""
	if !validActor {
		return false
	}
	switch c.Domain {
	case "user":
		return c.TenantID == ""
	case "staff", "member":
		return c.TenantID != ""
	}
	return false
}

// Begin 保存本次授权信息，外部服务商只收到随机 state。
func Begin(ctx context.Context, store Tickets, scope Context, redirectURI string) (string, Attempt, error) {
	if !scope.valid() || redirectURI == "" {
		return "", Attempt{}, ErrState
	}
	a := Attempt{Context: scope, RedirectURI: redirectURI, Verifier: oauth2.GenerateVerifier(), Nonce: randomID()}
	state := randomID()
	raw, err := json.Marshal(a)
	if err != nil {
		return "", Attempt{}, err
	}
	if err = store.PutEphemeralTicket(ctx, "oauth_state:"+state, string(raw), 10*time.Minute); err != nil {
		return "", Attempt{}, err
	}
	return state, a, nil
}

// Consume 先原子核销，失败也不得重试同一授权码。回调必须重新加载可用连接和允许的回调列表。
func Consume(ctx context.Context, store Tickets, scope Context, state string) (Attempt, error) {
	if !scope.valid() || len(state) != 43 {
		return Attempt{}, ErrState
	}
	raw, err := store.TakeEphemeralTicket(ctx, "oauth_state:"+state)
	if err != nil {
		return Attempt{}, err
	}
	var a Attempt
	if json.Unmarshal([]byte(raw), &a) != nil || a.Context != scope || a.Nonce == "" || a.Verifier == "" || a.RedirectURI == "" {
		return Attempt{}, ErrState
	}
	return a, nil
}

// ValidProtocol 禁止把未验证的 OAuth 资料标成可信发行方。
func ValidProtocol(protocol, issuer string) bool {
	switch protocol {
	case "", "oauth2":
		return issuer == ""
	case "oidc":
		return ValidIssuer(issuer)
	}
	return false
}

// Repository 由各服务提供票据存储和外部协议适配。
type Repository interface {
	Tickets
	OIDCRepo
}

// Start 为当前连接创建授权，返回浏览器跳转链接和用于关联回调的随机值。
func Start(ctx context.Context, r Repository, c Context, redirect, raw, scope string) (string, string, error) {
	state, a, err := Begin(ctx, r, c, redirect)
	if err != nil {
		return "", "", err
	}
	var target string
	if c.Issuer != "" {
		target, err = r.OIDCAuthorize(ctx, a, scope, state)
	} else {
		target, err = OAuthAuthorizeURL(raw, state, a, true)
	}
	return target, state, err
}
