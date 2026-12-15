package thirdlogin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/zhixingdx/public/pkg/safehttp"
	"golang.org/x/oauth2"
)

var ErrProvider = errors.New("第三方认证源验证失败")

// ValidIssuer 发行方只允许服务端配置的 HTTPS 地址，保留路径及末尾斜线的精确语义。
func ValidIssuer(raw string) bool {
	u, err := url.Parse(raw)
	return len(raw) <= 400 && err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && !strings.Contains(raw, "#")
}

type limitedTransport struct{ base http.RoundTripper }

func (t limitedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, ErrProvider
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, ErrProvider
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, 1<<20)
	return resp, nil
}

var oidcHTTP = func() *http.Client {
	client := safehttp.NewPublicClient(15 * time.Second)
	client.Transport = limitedTransport{client.Transport}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return ErrProvider }
	return client
}()

// OIDC 使用受控 HTTP 客户端访问发现文档、JWKS、令牌和 UserInfo 端点。
type OIDC struct {
	provider *oidc.Provider
	config   oauth2.Config
	attempt  Attempt
	client   *http.Client
}

func Discover(ctx context.Context, a Attempt, scope, secret string) (*OIDC, error) {
	return discover(ctx, a, scope, secret, oidcHTTP)
}

func discover(ctx context.Context, a Attempt, scope, secret string, client *http.Client) (*OIDC, error) {
	if !ValidIssuer(a.Issuer) || a.Verifier == "" || a.Nonce == "" || a.ClientID == "" || a.RedirectURI == "" {
		return nil, ErrProvider
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), a.Issuer)
	if err != nil {
		return nil, ErrProvider
	}
	endpoint := provider.Endpoint()
	for _, raw := range []string{endpoint.AuthURL, endpoint.TokenURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return nil, ErrProvider
		}
	}
	var metadata struct {
		Auth []string `json:"token_endpoint_auth_methods_supported"`
	}
	if provider.Claims(&metadata) != nil {
		return nil, ErrProvider
	}
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	if secret == "" || (!slices.Contains(metadata.Auth, "client_secret_basic") && slices.Contains(metadata.Auth, "client_secret_post")) {
		endpoint.AuthStyle = oauth2.AuthStyleInParams
	}
	scopes := strings.Fields(scope)
	if !slices.Contains(scopes, oidc.ScopeOpenID) {
		scopes = append(scopes, oidc.ScopeOpenID)
	}
	return &OIDC{provider: provider, client: client, attempt: a, config: oauth2.Config{ClientID: a.ClientID, ClientSecret: secret, Endpoint: endpoint, RedirectURL: a.RedirectURI, Scopes: scopes}}, nil
}

func (c *OIDC) AuthorizeURL(state string) string {
	return c.config.AuthCodeURL(state, oauth2.S256ChallengeOption(c.attempt.Verifier), oidc.Nonce(c.attempt.Nonce))
}

// Profile 只包含已核验身份及资料，令牌不能透传到本地账号或调用方。
type Profile struct {
	Issuer  string
	Subject string
	Claims  map[string]any
}

// VerifiedContact 防止用标准声明的验证标志为另一个自定义字段背书。
func (p Profile) VerifiedContact(key, value string) bool {
	return (key == "email" || key == "phone_number") && value != "" && p.Claims[key] == value && p.Claims[key+"_verified"] == true
}

func (c *OIDC) Exchange(ctx context.Context, code string) (Profile, error) {
	ctx = oidc.ClientContext(ctx, c.client)
	token, err := c.config.Exchange(ctx, code, oauth2.VerifierOption(c.attempt.Verifier))
	if err != nil {
		return Profile{}, ErrProvider
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := c.provider.VerifierContext(ctx, &oidc.Config{ClientID: c.config.ClientID}).Verify(ctx, raw)
	if err != nil || id.Issuer != c.attempt.Issuer || id.Subject == "" || strings.TrimSpace(id.Subject) != id.Subject || len(id.Subject) > 255 || id.Nonce != c.attempt.Nonce || id.IssuedAt.IsZero() || id.IssuedAt.After(time.Now().Add(time.Minute)) {
		return Profile{}, ErrProvider
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(token.AccessToken) != nil {
		return Profile{}, ErrProvider
	}
	var verified struct {
		AZP string `json:"azp"`
	}
	if id.Claims(&verified) != nil || (len(id.Audience) > 1 || verified.AZP != "") && verified.AZP != c.config.ClientID {
		return Profile{}, ErrProvider
	}
	var claims map[string]any
	if id.Claims(&claims) != nil {
		return Profile{}, ErrProvider
	}
	if c.provider.UserInfoEndpoint() != "" {
		info, err := c.provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err != nil || info.Subject != id.Subject {
			return Profile{}, ErrProvider
		}
		var extra map[string]any
		if info.Claims(&extra) != nil {
			return Profile{}, ErrProvider
		}
		for k, v := range extra {
			if _, exists := claims[k]; !exists {
				claims[k] = v
			}
		}
	}
	return Profile{Issuer: id.Issuer, Subject: id.Subject, Claims: claims}, nil
}

// OAuthAuthorizeURL 只覆盖服务端模板中的本次授权参数，不从浏览器读入端点。
func OAuthAuthorizeURL(raw, state string, a Attempt, pkce bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return "", ErrProvider
	}
	q := u.Query()
	q.Set("state", state)
	q.Set("redirect_uri", a.RedirectURI)
	q.Set("client_id", a.ClientID)
	q.Set("response_type", "code")
	if pkce {
		q.Set("code_challenge", oauth2.S256ChallengeFromVerifier(a.Verifier))
		q.Set("code_challenge_method", "S256")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// OIDCRepo 由服务的 Data 仓储提供，业务层只接收已验证的用户信息。
type OIDCRepo interface {
	OIDCAuthorize(context.Context, Attempt, string, string) (string, error)
	OIDCExchange(context.Context, Attempt, string, string, string) (Profile, error)
}

// Client 复用标准发现与换票，避免在各服务分别构造底层 HTTP 请求。
type Client struct{}

func (Client) OIDCAuthorize(ctx context.Context, a Attempt, scope, state string) (string, error) {
	c, err := Discover(ctx, a, scope, "")
	if err != nil {
		return "", err
	}
	return c.AuthorizeURL(state), nil
}

func (Client) OIDCExchange(ctx context.Context, a Attempt, scope, secret, code string) (Profile, error) {
	c, err := Discover(ctx, a, scope, secret)
	if err != nil {
		return Profile{}, err
	}
	return c.Exchange(ctx, code)
}
