// Package trace trace
package trace

import (
	"context"

	"github.com/go-kratos/kratos/contrib/otel/v3/tracing"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/zhixingdx/public/api/config/v1"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// WithReplyMiddleware 将 traceID 写入请求头
func WithReplyMiddleware() middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req interface{}) (reply interface{}, err error) {
			reply, err = handler(ctx, req)
			if tr, ok := transport.FromServerContext(ctx); ok {
				if traceID := tracing.TraceID(ctx); traceID != "" {
					tr.ReplyHeader().Set("X-Trace-Id", traceID)
				}
			}
			return
		}
	}
}

// CreateMiddleware 复用全局追踪，保留各 HTTP 监听器的区分信息。
func CreateMiddleware(conf *config.ServerItem, traceConfig *config.Trace) []middleware.Middleware {
	if conf == nil || conf.Addr == "" || !conf.IsTrace || traceConfig == nil {
		return nil
	}
	// 监听器标签只属于本次请求。另建 Provider 会改写服务名，并漏掉应用关停时的批量导出。
	chain := []middleware.Middleware{tracing.Server(tracing.WithTracerProvider(otel.GetTracerProvider())), WithReplyMiddleware()}
	if conf.TracePrefix != "" || conf.TraceSuffix != "" {
		listener := attribute.String("pivot.listener.name", conf.TracePrefix+traceConfig.Service+conf.TraceSuffix)
		chain = append(chain, func(next middleware.Handler) middleware.Handler {
			return func(ctx context.Context, req any) (any, error) {
				trace.SpanFromContext(ctx).SetAttributes(listener)
				return next(ctx, req)
			}
		})
	}
	return chain
}
