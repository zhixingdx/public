// Package server 提供平台统一的 HTTP 与内网 gRPC 服务装配。
package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-kratos/kratos/contrib/otel/v3/metrics"
	"github.com/go-kratos/kratos/contrib/otel/v3/tracing"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/middleware/logging"
	"github.com/go-kratos/kratos/v3/middleware/metadata"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	"github.com/go-kratos/kratos/v3/transport/grpc"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/lang"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	ymetrics "github.com/zhixingdx/public/pkg/middleware/metrics"
	"github.com/zhixingdx/public/pkg/utils"
	"go.opentelemetry.io/otel"
	googlegrpc "google.golang.org/grpc"
)

// LocalizedGRPCErrorMiddleware 统一脱敏 gRPC 未分类内部错误与下游原始调试文本，保留已分类 *kerrors.Error 与结构化 ErrorInfo。
func LocalizedGRPCErrorMiddleware(commonLang *lang.CommonLang) middleware.Middleware {
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			reply, err := next(ctx, req)
			if err != nil {
				return nil, lang.LocalizeOrSanitizeError(ctx, err, commonLang, nil)
			}
			return reply, nil
		}
	}
}

type grpcBuildOptions struct {
	serverOptions    []grpc.ServerOption
	middlewares      []middleware.Middleware
	errorMiddleware  middleware.Middleware
	disableErrorMW   bool
}

// GRPCOption 配置平台标准 gRPC Server 装配参数。
type GRPCOption func(*grpcBuildOptions)

// WithGRPCServerOptions 追加底层 Kratos gRPC ServerOption。
func WithGRPCServerOptions(opts ...grpc.ServerOption) GRPCOption {
	return func(o *grpcBuildOptions) {
		o.serverOptions = append(o.serverOptions, opts...)
	}
}

// WithGRPCMiddlewares 追加服务级 Kratos 中间件（挂在恢复、追踪、日志、指标、元数据与错误脱敏中间件之后）。
func WithGRPCMiddlewares(ms ...middleware.Middleware) GRPCOption {
	return func(o *grpcBuildOptions) {
		o.middlewares = append(o.middlewares, ms...)
	}
}

// WithGRPCErrorMiddleware 使用自定义错误本地化/脱敏中间件替代默认的 LocalizedGRPCErrorMiddleware。
func WithGRPCErrorMiddleware(mw middleware.Middleware) GRPCOption {
	return func(o *grpcBuildOptions) {
		o.errorMiddleware = mw
		o.disableErrorMW = mw == nil
	}
}

// NewGRPCServer 创建零 panic、默认绑定脱敏单层恢复与四语种错误脱敏中间件的内网 gRPC Server。
func NewGRPCServer(
	conf *config.ServerItem,
	logger log.Logger,
	commonLang *lang.CommonLang,
	opts ...GRPCOption,
) (*grpc.Server, error) {
	if conf == nil || strings.TrimSpace(conf.Addr) == "" {
		return nil, nil
	}
	cfg := grpcBuildOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	serverOpts := append([]grpc.ServerOption(nil), cfg.serverOptions...)
	if files := conf.GetMtls(); files != nil {
		tlsConfig, err := loadGRPCMutualTLS(files)
		if err != nil {
			return nil, fmt.Errorf("server.grpc.mtls: %w", err)
		}
		serverOpts = append(serverOpts, grpc.TLSConfig(tlsConfig))
	}

	var ms []middleware.Middleware
	if !cfg.disableErrorMW {
		if cfg.errorMiddleware != nil {
			ms = append(ms, cfg.errorMiddleware)
		} else if commonLang != nil {
			ms = append(ms, LocalizedGRPCErrorMiddleware(commonLang))
		}
	}
	ms = append(ms, cfg.middlewares...)
	return buildKratosGRPCServer(conf, logger, serverOpts, ms...), nil
}

func buildKratosGRPCServer(
	conf *config.ServerItem,
	logger log.Logger,
	serverOptions []grpc.ServerOption,
	ms ...middleware.Middleware,
) *grpc.Server {
	filteredLogger := SanitizeTransportLogger(logger)
	slogLogger := log.AsSlog(filteredLogger)

	opts := append([]grpc.ServerOption(nil), serverOptions...)
	if conf.Network != "" {
		opts = append(opts, grpc.Network(conf.Network))
	}
	if conf.Addr != "" {
		opts = append(opts, grpc.Address(conf.Addr))
	}
	if conf.Timeout != nil {
		opts = append(opts, grpc.Timeout(conf.Timeout.AsDuration()))
	}

	use := []middleware.Middleware{
		recovery.Recovery(recovery.WithLogger(slogLogger)),
	}
	if conf.IsTrace {
		use = append(use, tracing.Server(tracing.WithTracerProvider(otel.GetTracerProvider())))
	}
	if conf.IsLog {
		use = append(use, logging.Server(slogLogger))
	}
	if conf.IsMetrics {
		metricRequests, metricSeconds := ymetrics.GetDefaultMetrics(nil)
		use = append(use, metrics.Server(
			metrics.WithSeconds(metricSeconds),
			metrics.WithRequests(metricRequests),
		))
	}
	use = append(use, metadata.Server())
	if len(ms) > 0 {
		use = append(use, ms...)
	}

	opts = append(opts, grpc.Middleware(use...))
	// 添加服务端 keepalive 配置，允许客户端发送 ping，避免 "too_many_pings" 错误
	opts = append(opts, grpc.Options(utils.GRPCServerKeepaliveOptions()...))
	return grpc.NewServer(opts...)
}

// RegisterGRPCMethods 按显式方法名白名单裁剪 google.golang.org/grpc.ServiceDesc 并注册到内网 gRPC Server。
// 未列入白名单的 HTTP 专属 RPC 在传输层直接返回 Unimplemented；若白名单包含描述符中不存在的方法名，启动期立即 panic 防止拼写漂移。
func RegisterGRPCMethods(rpc *grpc.Server, desc *googlegrpc.ServiceDesc, srv any, allowedMethods ...string) {
	if rpc == nil || desc == nil || srv == nil || len(allowedMethods) == 0 {
		return
	}
	want := make(map[string]bool, len(allowedMethods))
	for _, name := range allowedMethods {
		if name == "" {
			panic(fmt.Sprintf("%s: gRPC 白名单方法名不能为空", desc.ServiceName))
		}
		want[name] = false
	}
	filtered := googlegrpc.ServiceDesc{
		ServiceName: desc.ServiceName,
		HandlerType: desc.HandlerType,
		Metadata:    desc.Metadata,
	}
	for _, method := range desc.Methods {
		if _, ok := want[method.MethodName]; ok {
			want[method.MethodName] = true
			filtered.Methods = append(filtered.Methods, method)
		}
	}
	for _, stream := range desc.Streams {
		if _, ok := want[stream.StreamName]; ok {
			want[stream.StreamName] = true
			filtered.Streams = append(filtered.Streams, stream)
		}
	}
	for name, matched := range want {
		if !matched {
			panic(fmt.Sprintf("%s: 未知的 gRPC 白名单方法 %q", desc.ServiceName, name))
		}
	}
	rpc.RegisterService(&filtered, srv)
}
