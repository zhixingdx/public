package server

import (
	"context"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

// 在 metadata.Server 后补齐传播语言。业务代码并发读取时无需改写请求上下文。
func propagateLanguage(next middleware.Handler) middleware.Handler {
	return func(ctx context.Context, req any) (any, error) {
		if preferred := lang.GetAccept(ctx); preferred != "" {
			if current, _ := meta.GetValue(ctx, "language"); current != preferred {
				ctx = meta.SetValue(ctx, "language", preferred)
			}
		}
		return next(ctx, req)
	}
}
