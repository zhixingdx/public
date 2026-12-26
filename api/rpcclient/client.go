// Package rpcclient 提供平台服务客户端唯一标准的云原生 gRPC 连接配置（惰性建连、自动双向 mTLS、服务身份注入、追踪与保活）。
package rpcclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/go-kratos/kratos/contrib/otel/v3/tracing"
	kratosmetadata "github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/middleware/metadata"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	"github.com/go-kratos/kratos/v3/transport"
	_ "github.com/go-kratos/kratos/v3/transport/grpc/resolver/direct"
	"github.com/zhixingdx/public/api/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	grpcmd "google.golang.org/grpc/metadata"
)

const serviceIDHeader = "x-md-global-service-id"

// Option 配置出站 gRPC 连接选项。
type Option func(*connectOptions)

type connectOptions struct {
	callerService string
	targetService string
	clientTLS     *config.ClientTLS
	tlsConfig     *tls.Config
	timeout       time.Duration
	hasTimeout    bool
	dialOptions   []grpc.DialOption
}

// WithCallerService 自动在出站 gRPC 请求未显式指定 x-md-global-service-id 时注入本服务标识。
func WithCallerService(caller string) Option {
	return func(o *connectOptions) {
		o.callerService = strings.TrimSpace(caller)
	}
}

// WithTargetService 指定目标服务名，用于匹配 ClientTLS.serverNames 中的独立 SNI。
func WithTargetService(target string) Option {
	return func(o *connectOptions) {
		o.targetService = strings.TrimSpace(target)
	}
}

// WithClientTLS 启用基于文件路径配置的客户端工作负载证书（TLS 1.3 双向认证）。
func WithClientTLS(tlsConf *config.ClientTLS) Option {
	return func(o *connectOptions) {
		o.clientTLS = tlsConf
	}
}

// WithTLSConfig 启用已构造并校验证书链的自定义客户端 TLS 配置（如多租户 SPIFFE 独立审计连接）。
func WithTLSConfig(tlsConf *tls.Config) Option {
	return func(o *connectOptions) {
		o.tlsConfig = tlsConf
	}
}

// WithTimeout 覆盖单次调用超时。shared-ai 默认 10 分钟，其他服务默认 6 秒。传 0 时只使用调用方的截止时间。
func WithTimeout(timeout time.Duration) Option {
	return func(o *connectOptions) {
		o.timeout = timeout
		o.hasTimeout = true
	}
}

// WithDialOptions 追加底层 gRPC DialOption（如非幂等投递场景的 grpc.WithDisableRetry）。
func WithDialOptions(opts ...grpc.DialOption) Option {
	return func(o *connectOptions) {
		o.dialOptions = append(o.dialOptions, opts...)
	}
}

// ConnectWithConfig 按服务全局配置创建出站 gRPC 连接（未配置 grpcClientTLS 时走受信内网明文），调用方须在停机时调用 conn.Close()。
func ConnectWithConfig(endpoint string, c *config.Config, targetService string, opts ...Option) (*grpc.ClientConn, error) {
	merged := []Option{WithTargetService(targetService)}
	if c != nil {
		if c.GetGrpcClientTLS() != nil {
			merged = append(merged, WithClientTLS(c.GetGrpcClientTLS()))
		}
		if name := strings.TrimSpace(c.GetServer().GetName()); name != "" {
			merged = append(merged, WithCallerService(name))
		}
	}
	merged = append(merged, opts...)
	return Dial(endpoint, merged...)
}

// Dial 按给定端点与选项创建惰性建连（IDLE）且带追踪、元数据与保活的云原生 gRPC ClientConn。
// 保持默认 pick_first 惰性连接语义：既不在初始化期抢跑 conn.Connect() 触发 DNS 负缓存退避，也在对端滚动重启发送 GOAWAY 时平滑回到 IDLE。
func Dial(endpoint string, opts ...Option) (*grpc.ClientConn, error) {
	cfg := &connectOptions{
		timeout: 6 * time.Second,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	if !cfg.hasTimeout && cfg.targetService == "shared-ai" {
		cfg.timeout = config.DefaultAITimeout
	}
	middlewares := []middleware.Middleware{
		recovery.Recovery(),
		hopCallerMiddleware(cfg.callerService),
		metadata.Client(),
		tracing.Client(),
	}
	chained := middleware.Chain(middlewares...)

	var resolvedTLS *tls.Config
	switch {
	case cfg.tlsConfig != nil:
		resolvedTLS = cfg.tlsConfig
	case cfg.clientTLS != nil:
		tlsConfig, err := buildClientTLSConfig(cfg.clientTLS, cfg.targetService)
		if err != nil {
			return nil, fmt.Errorf("grpcClientTLS: %w", err)
		}
		resolvedTLS = tlsConfig
	}

	dialOpts := []grpc.DialOption{
		grpc.WithChainUnaryInterceptor(unaryClientInterceptor(chained, cfg.timeout)),
		grpc.WithChainStreamInterceptor(streamClientInterceptor(chained)),
		grpc.WithStatsHandler(&tracing.ClientHandler{}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time: 30 * time.Second, Timeout: 3 * time.Second, PermitWithoutStream: true,
		}),
	}
	if resolvedTLS != nil {
		dialOpts = append(dialOpts, grpc.WithTransportCredentials(credentials.NewTLS(resolvedTLS)))
	} else {
		dialOpts = append(dialOpts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}
	dialOpts = append(dialOpts, cfg.dialOptions...)
	return grpc.NewClient(endpoint, dialOpts...)
}

func unaryClientInterceptor(chained middleware.Middleware, timeout time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		tr := &clientTransport{
			endpoint:    cc.Target(),
			operation:   method,
			reqHeader:   headerCarrier{},
			replyHeader: headerCarrier{},
		}
		ctx = transport.NewClientContext(ctx, tr)
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		h := chained(func(ctx context.Context, req any) (any, error) {
			ctx = appendCarrierToOutgoing(ctx, tr.reqHeader)
			return reply, invoker(ctx, method, req, reply, cc, opts...)
		})
		_, err := h(ctx, req)
		return err
	}
}

func streamClientInterceptor(chained middleware.Middleware) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		tr := &clientTransport{
			endpoint:    cc.Target(),
			operation:   method,
			reqHeader:   headerCarrier{},
			replyHeader: headerCarrier{},
		}
		ctx = transport.NewClientContext(ctx, tr)
		var stream grpc.ClientStream
		h := chained(func(ctx context.Context, _ any) (any, error) {
			ctx = appendCarrierToOutgoing(ctx, tr.reqHeader)
			cs, err := streamer(ctx, desc, cc, method, opts...)
			stream = cs
			return cs, err
		})
		if _, err := h(ctx, nil); err != nil {
			return nil, err
		}
		return stream, nil
	}
}

func appendCarrierToOutgoing(ctx context.Context, carrier headerCarrier) context.Context {
	if len(carrier) == 0 {
		return ctx
	}
	pairs := make([]string, 0, len(carrier)*2)
	for k, vals := range grpcmd.MD(carrier) {
		for _, v := range vals {
			pairs = append(pairs, k, v)
		}
	}
	if len(pairs) == 0 {
		return ctx
	}
	return grpcmd.AppendToOutgoingContext(ctx, pairs...)
}

type clientTransport struct {
	endpoint    string
	operation   string
	reqHeader   headerCarrier
	replyHeader headerCarrier
}

func (tr *clientTransport) Kind() transport.Kind            { return transport.KindGRPC }
func (tr *clientTransport) Endpoint() string                { return tr.endpoint }
func (tr *clientTransport) Operation() string               { return tr.operation }
func (tr *clientTransport) RequestHeader() transport.Header { return tr.reqHeader }
func (tr *clientTransport) ReplyHeader() transport.Header   { return tr.replyHeader }

type headerCarrier grpcmd.MD

func (mc headerCarrier) Get(key string) string {
	vals := grpcmd.MD(mc).Get(key)
	if len(vals) > 0 {
		return vals[0]
	}
	return ""
}

func (mc headerCarrier) Set(key, value string) {
	grpcmd.MD(mc).Set(key, value)
}

func (mc headerCarrier) Add(key, value string) {
	grpcmd.MD(mc).Append(key, value)
}

func (mc headerCarrier) Keys() []string {
	keys := make([]string, 0, len(mc))
	for k := range grpcmd.MD(mc) {
		keys = append(keys, k)
	}
	return keys
}

func (mc headerCarrier) Values(key string) []string {
	return grpcmd.MD(mc).Get(key)
}

// hopCallerMiddleware 确保 x-md-global-service-id 严格保持逐跳（hop-by-hop）调用方语义：
// 剥离入站 ServerContext 中上游服务遗留的 x-md-global-service-id，防止经 metadata.Client() 叠加产生多值或冒用上游身份；
// 若当前客户端未通过 ClientContext 或 OutgoingContext 显式指定，则注入本服务标识。
func hopCallerMiddleware(caller string) middleware.Middleware {
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if serverMD, ok := kratosmetadata.FromServerContext(ctx); ok {
				hasInboundCaller := false
				for k := range serverMD {
					if strings.EqualFold(k, serviceIDHeader) {
						hasInboundCaller = true
						break
					}
				}
				if hasInboundCaller {
					cleaned := serverMD.Clone()
					for k := range cleaned {
						if strings.EqualFold(k, serviceIDHeader) {
							delete(cleaned, k)
						}
					}
					ctx = kratosmetadata.NewServerContext(ctx, cleaned)
				}
			}
			if caller != "" {
				outMD, hasOut := grpcmd.FromOutgoingContext(ctx)
				hasExplicitOut := hasOut && len(outMD.Get(serviceIDHeader)) > 0
				clientMD, hasClient := kratosmetadata.FromClientContext(ctx)
				hasExplicitClient := hasClient && len(clientMD.Values(serviceIDHeader)) > 0
				if !hasExplicitOut && !hasExplicitClient {
					var nextMD kratosmetadata.Metadata
					if hasClient {
						nextMD = clientMD.Clone()
					} else {
						nextMD = kratosmetadata.Metadata{}
					}
					nextMD.Set(serviceIDHeader, caller)
					ctx = kratosmetadata.NewClientContext(ctx, nextMD)
				}
			}
			return next(ctx, req)
		}
	}
}

func buildClientTLSConfig(files *config.ClientTLS, targetService string) (*tls.Config, error) {
	if files.GetCertFile() == "" || files.GetKeyFile() == "" || files.GetCaFile() == "" {
		return nil, fmt.Errorf("需要同时配置 certFile、keyFile 和 caFile")
	}
	cert, err := tls.LoadX509KeyPair(files.GetCertFile(), files.GetKeyFile())
	if err != nil {
		return nil, err
	}
	pemBytes, err := os.ReadFile(files.GetCaFile())
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("无效的服务端 CA 证书")
	}
	serverName := strings.TrimSpace(files.GetServerNames()[targetService])
	if serverName == "" {
		serverName = strings.TrimSpace(files.GetServerName())
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      roots,
		ServerName:   serverName,
		Certificates: []tls.Certificate{cert},
	}, nil
}
