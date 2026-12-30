package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// httpHint 列出允许从 HTTP 进入跨服务元数据的字段。租户和渠道仅供选择资源，
// 登录与资源归属仍由对应业务入口核验。小程序登录还需用 appid 选择微信配置。
func httpHint(key string) bool {
	switch key {
	case meta.TenantIDHeader, "x-md-global-realm", "x-md-global-language",
		"x-md-global-client-id", "x-md-global-app", "x-md-global-platform",
		"x-md-global-channel", "x-md-global-use-type", "x-md-global-wechat-mini-appid":
		return true
	}
	return false
}

type httpIdentityClaimKey struct{}

// HasHTTPIdentityClaim 供要求显式拒绝自报账号的入口使用。只记录出现过，不保留原值。
func HasHTTPIdentityClaim(ctx context.Context) bool {
	present, _ := ctx.Value(httpIdentityClaimKey{}).(bool)
	return present
}

// HTTPMetadata 在路由和自定义过滤器执行前构造 HTTP 的传播上下文。
// 保留原有多值供需要唯一租户、渠道的入口校验，身份选择和受限令牌只能在本跳核验。
func HTTPMetadata(next http.Handler, localToken string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		md := metadata.New()
		header := r.Header.Clone()
		claim := false
		for name, values := range header {
			key := strings.ToLower(name)
			if !strings.HasPrefix(key, "x-md-") {
				continue
			}
			if httpHint(key) {
				for _, value := range values {
					md.Add(key, value)
				}
				continue
			}
			switch key {
			case meta.IdentityHeader, localToken:
				continue
			case meta.ServiceIDHeader, meta.MemberIDHeader, "x-md-global-user-id", "x-md-global-staff-id", "x-md-global-student-id":
				claim = true
			}
			delete(header, name)
		}
		ctx := metadata.NewServerContext(r.Context(), md)
		if claim {
			ctx = context.WithValue(ctx, httpIdentityClaimKey{}, true)
		}
		req := r.WithContext(ctx)
		req.Header = header
		next.ServeHTTP(w, req)
	})
}

// ClearHTTPIdentity 在单独装配认证中间件时也只保留 HTTP 提示，不修改上游共享的元数据。
func ClearHTTPIdentity(ctx context.Context) context.Context {
	md, _ := metadata.FromServerContext(ctx)
	for key := range md {
		if !httpHint(key) {
			clean := md.Clone()
			for k := range clean {
				if !httpHint(k) {
					delete(clean, k)
				}
			}
			return metadata.NewServerContext(ctx, clean)
		}
	}
	return ctx
}

// ClearHTTPTenantID 清除外部 HTTP 请求自报的租户报头，避免固定租户鉴权面被客户端请求头污染下游业务上下文。
func ClearHTTPTenantID(ctx context.Context) context.Context {
	if incoming, ok := metadata.FromServerContext(ctx); ok {
		clean := incoming.Clone()
		for k := range clean {
			if strings.EqualFold(k, meta.TenantIDHeader) {
				delete(clean, k)
			}
		}
		ctx = metadata.NewServerContext(ctx, clean)
	}
	return ctx
}
