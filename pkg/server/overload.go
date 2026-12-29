package server

import (
	"context"
	"sync"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/middleware/ratelimit"
	"github.com/go-kratos/kratos/v3/transport"
)

// overload 为每个监听器的每个注册操作独立维护 Kratos BBR。HTTP 使用路由模板或方法名，
// 不以请求中的对象 ID 分组。标准 gRPC 探针已在原生拦截器鉴权，不参与业务限流。
func overload(options ...ratelimit.Option) middleware.Middleware {
	var methods sync.Map
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok || (tr.Kind() == transport.KindGRPC && isStandardHealthMethod(tr.Operation())) {
				return next(ctx, req)
			}
			op := tr.Operation()
			limiter, ok := methods.Load(op)
			if !ok {
				limiter, _ = methods.LoadOrStore(op, ratelimit.Server(options...))
			}
			return limiter.(middleware.Middleware)(next)(ctx, req)
		}
	}
}
