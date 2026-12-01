// Package rpcclient 提供平台服务客户端共用的 Kratos 连接配置（支持受信内网与可选客户端工作负载 mTLS）。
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
	kgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
	"github.com/zhixingdx/public/api/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
)

const serviceIDHeader = "x-md-global-service-id"

// Option 配置出站 gRPC 连接选项。
type Option func(*connectOptions)

type connectOptions struct {
	callerService string
	targetService string
	clientTLS     *config.ClientTLS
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

// WithClientTLS 启用客户端工作负载证书（TLS 1.3 双向认证）。
func WithClientTLS(tlsConf *config.ClientTLS) Option {
	return func(o *connectOptions) {
		o.clientTLS = tlsConf
	}
}

// Connect 创建带元数据传播、追踪和保活的服务连接。
func Connect(endpoint string, opts ...Option) *grpc.ClientConn {
	conn, err := Dial(endpoint, opts...)
	if err != nil {
		panic(err)
	}
	return conn
}

// ConnectWithConfig 按服务全局配置创建出站 gRPC 连接（未配置 grpcClientTLS 时走受信内网明文）。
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

// MustConnectWithConfig 创建连接，证书或地址配置非法时在启动期直接 panic。
func MustConnectWithConfig(endpoint string, c *config.Config, targetService string, opts ...Option) *grpc.ClientConn {
	conn, err := ConnectWithConfig(endpoint, c, targetService, opts...)
	if err != nil {
		panic(err)
	}
	return conn
}

// Dial 按给定端点与选项创建 Kratos gRPC ClientConn。
func Dial(endpoint string, opts ...Option) (*grpc.ClientConn, error) {
	cfg := &connectOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	middlewares := []middleware.Middleware{recovery.Recovery()}
	if cfg.callerService != "" {
		middlewares = append(middlewares, injectCallerMiddleware(cfg.callerService))
	}
	middlewares = append(middlewares, metadata.Client(), tracing.Client())

	clientOpts := []kgrpc.ClientOption{
		kgrpc.WithEndpoint(endpoint),
		kgrpc.WithTimeout(6 * time.Second),
		kgrpc.WithMiddleware(middlewares...),
		kgrpc.WithOptions(
			grpc.WithStatsHandler(&tracing.ClientHandler{}),
			grpc.WithKeepaliveParams(keepalive.ClientParameters{
				Time: 30 * time.Second, Timeout: 3 * time.Second, PermitWithoutStream: true,
			}),
		),
	}
	if cfg.clientTLS != nil {
		tlsConfig, err := buildClientTLSConfig(cfg.clientTLS, cfg.targetService)
		if err != nil {
			return nil, fmt.Errorf("grpcClientTLS: %w", err)
		}
		clientOpts = append(clientOpts, kgrpc.WithTLSConfig(tlsConfig))
	}
	return kgrpc.NewClient(context.Background(), clientOpts...)
}

func injectCallerMiddleware(caller string) middleware.Middleware {
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if md, ok := kratosmetadata.FromClientContext(ctx); !ok || len(md.Values(serviceIDHeader)) == 0 {
				var nextMD kratosmetadata.Metadata
				if ok {
					nextMD = md.Clone()
				} else {
					nextMD = kratosmetadata.Metadata{}
				}
				nextMD.Set(serviceIDHeader, caller)
				ctx = kratosmetadata.NewClientContext(ctx, nextMD)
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
