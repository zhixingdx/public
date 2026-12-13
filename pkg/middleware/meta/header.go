// Package meta header
package meta

import (
	"context"
	"strings"

	"github.com/go-kratos/kratos/v3/transport"
)

// GetRequestHeader 获取相关
func GetRequestHeader(ctx context.Context) (transport.Header, bool) {
	t, boo := transport.FromServerContext(ctx)
	if !boo {
		return nil, boo
	}
	return t.RequestHeader(), boo
}

// GetRequestHeaderVal 获取 Header 的 val 值
func GetRequestHeaderVal(ctx context.Context, key string) string {
	h, b := GetRequestHeader(ctx)
	if !b {
		return ""
	}
	return h.Get(key)
}

// GetAuthorization 获取 Header Authorization 的值
func GetAuthorization(ctx context.Context) string {
	return GetRequestHeaderVal(ctx, "Authorization")
}

// HasAccessTokenHeader 判断请求是否显式携带了 Authorization 或 accessToken 认证头（即使令牌格式为空白或畸形）。
func HasAccessTokenHeader(ctx context.Context) bool {
	return GetAuthorization(ctx) != "" || GetRequestHeaderVal(ctx, "accessToken") != ""
}

// OAuthAccessToken 取调用方提交的用户令牌。IAM 转交给 base-user 时使用同一提取规则。
func OAuthAccessToken(ctx context.Context, token string) string {
	if token != "" {
		return token
	}
	if token = GetRequestHeaderVal(ctx, "accessToken"); token != "" {
		return token
	}
	auth := GetAuthorization(ctx)
	if scheme, value, ok := strings.Cut(auth, " "); ok && strings.EqualFold(scheme, "Bearer") {
		return value
	}
	return auth
}

// GetUserAgent 获取 Header User-Agent 的值
func GetUserAgent(ctx context.Context) string {
	return GetRequestHeaderVal(ctx, "User-Agent")
}

// GetContentType 获取 Header Content-Type 的值
func GetContentType(ctx context.Context) string {
	return GetRequestHeaderVal(ctx, "Content-Type")
}

// GetAcceptLanguage 获取 Header Accept-Language 的值
func GetAcceptLanguage(ctx context.Context) string {
	return GetRequestHeaderVal(ctx, "Accept-Language")
}

// GetReplyHeader _
func GetReplyHeader(ctx context.Context) (transport.Header, bool) {
	t, ok := transport.FromServerContext(ctx)
	if !ok {
		return nil, ok
	}
	return t.ReplyHeader(), ok
}
