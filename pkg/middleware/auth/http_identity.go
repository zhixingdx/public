package auth

import (
	"context"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// ClearHTTPIdentity 清除 HTTP 请求自报的主体身份，仅接受后续认证中间件注入的值。
func ClearHTTPIdentity(ctx context.Context) context.Context {
	if incoming, ok := metadata.FromServerContext(ctx); ok {
		// Kratos Set 忽略空字符串，必须在副本中删除，不能用空值覆盖或修改上游共享 map。
		clean := incoming.Clone()
		for k := range clean {
			if strings.EqualFold(k, "x-md-global-staff-id") ||
				strings.EqualFold(k, "x-md-global-user-id") ||
				strings.EqualFold(k, "x-md-global-member-id") ||
				strings.EqualFold(k, "x-md-global-identity") ||
				strings.EqualFold(k, "x-md-global-student-id") ||
				strings.EqualFold(k, "x-md-global-service-id") {
				delete(clean, k)
			}
		}
		ctx = metadata.NewServerContext(ctx, clean)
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
