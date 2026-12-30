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
	"github.com/zhixingdx/public/api/config/v1"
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
	trust            []methodTrust
	workloadBindings map[string]string
	registrations    []func(*grpc.Server)
	sensitive        []string
	methodAccess     []func(GRPCMethodAccess)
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
	rawOpts := utils.GRPCServerKeepaliveOptions()
	for _, register := range cfg.registrations {
		if register == nil {
			return nil, fmt.Errorf("gRPC 注册函数不能为空")
		}
	}
	if len(cfg.registrations) == 0 {
		return nil, fmt.Errorf("server.grpc.access 须通过 WithGRPCRegistration 在启动前注册方法")
	}
	for _, bind := range cfg.methodAccess {
		if bind == nil {
			return nil, fmt.Errorf("WithGRPCMethodAccess 的接收函数不能为空")
		}
	}
	access, err := newGRPCAccess(conf, logger, cfg.workloadBindings)
	if err != nil {
		return nil, err
	}
	tlsConfig, err := loadGRPCMutualTLS(conf.GetMtls())
	if err != nil {
		return nil, fmt.Errorf("server.grpc.mtls: %w", err)
	}
	access.domains, err = prepareTrustDomains(tlsConfig, strings.TrimSpace(conf.GetMtls().GetClientCaFile()), cfg.trust)
	if err != nil {
		return nil, fmt.Errorf("server.grpc.mtls: %w", err)
	}
	if !conf.GetAccess().GetEnabled() {
		return nil, fmt.Errorf("工作负载监听器须配置 server.grpc.access.enabled=true")
	}
	// 原生拦截器先于 Kratos 中间件执行，确保流在读取首条消息前已经鉴权。
	streamRecovery := recovery.Recovery(recovery.WithLogger(log.AsSlog(SanitizeTransportLogger(logger))))
	rawOpts = append(rawOpts, googlegrpc.UnaryInterceptor(access.unary), googlegrpc.StreamInterceptor(access.stream),
		googlegrpc.ChainStreamInterceptor(limitStreams(middleware.Chain(overload(), streamRecovery))))
	serverOpts = append(serverOpts, grpc.DisableReflection(), grpc.TLSConfig(tlsConfig))
	var ms []middleware.Middleware
	if !cfg.disableErrorMW {
		if cfg.errorMiddleware != nil {
			ms = append(ms, cfg.errorMiddleware)
		} else if commonLang != nil {
			ms = append(ms, LocalizedGRPCErrorMiddleware(commonLang))
		}
	}
	// 标准探针已通过原生证书校验，不携带业务租户。业务自行定义的 Health 仍须通过完整链路。
	if len(cfg.middlewares) > 0 {
		business := middleware.Chain(cfg.middlewares...)
		ms = append(ms, func(next middleware.Handler) middleware.Handler {
			handle := business(next)
			return func(ctx context.Context, req any) (any, error) {
				if method, ok := googlegrpc.Method(ctx); ok && isStandardHealthMethod(method) {
					return next(ctx, req)
				}
				return handle(ctx, req)
			}
		})
	}
	serverOpts = append(serverOpts, grpc.Options(rawOpts...))
	srv := buildKratosGRPCServer(conf, logger, serverOpts, ms...)
	internal := srv.GetServiceInfo()
	for _, register := range cfg.registrations {
		register(srv)
	}
	business := srv.GetServiceInfo()
	for service := range internal {
		delete(business, service)
	}
	rules, err := compileGRPCMethods(business, conf.GetAccess(), cfg.sensitive)
	if err != nil {
		_ = srv.Stop(context.Background())
		return nil, fmt.Errorf("server.grpc.access: %w", err)
	}
	if err = access.domains.bind(cfg.trust, business); err != nil {
		_ = srv.Stop(context.Background())
		return nil, fmt.Errorf("server.grpc.mtls: %w", err)
	}
	access.rules = rules
	for _, bind := range cfg.methodAccess {
		bind(access.allows)
	}
	return srv, nil
}

// limitStreams 在 Kratos 设置方法上下文后对整条流判断一次，避免按每帧重复占用配额。
func limitStreams(admit middleware.Middleware) googlegrpc.StreamServerInterceptor {
	return func(srv any, stream googlegrpc.ServerStream, _ *googlegrpc.StreamServerInfo, next googlegrpc.StreamHandler) error {
		_, err := admit(func(context.Context, any) (any, error) {
			return nil, next(srv, stream)
		})(stream.Context(), nil)
		return err
	}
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

	var use []middleware.Middleware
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
	// 指标覆盖过载拒绝，恢复位于 BBR 内部，业务 panic 也能归还并发配额。
	use = append(use, overload(), recovery.Recovery(recovery.WithLogger(slogLogger)), metadata.Server(), propagateLanguage)
	if len(ms) > 0 {
		use = append(use, ms...)
	}

	opts = append(opts, grpc.Middleware(use...))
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
