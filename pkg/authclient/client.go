// Package authclient 为账号目录建立独立的 Auth 工作负载连接。
package authclient

import (
	"context"
	"errors"
	"strings"

	km "github.com/go-kratos/kratos/v3/metadata"
	auth "github.com/zhixingdx/public/api/base/auth/v1"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/api/rpcclient"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"go.opentelemetry.io/otel/baggage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// New 由调用方 data 层在启动时按固定工作负载创建，停机时调用返回的释放函数。
// cert 非空时完整覆盖全局客户端证书。工作负载和目录归属由 Auth 核验实际对端证书。
func New(c *config.Config, workload string, cert *config.ClientTls) (auth.AuthInternalServiceClient, func(), error) {
	if !meta.ValidWorkloadName(workload) || workload == "base-auth" {
		return nil, nil, errors.New("认证客户端需要明确的账号目录工作负载")
	}
	const target = "base-auth"
	endpoint := strings.TrimSpace(c.GetServices()[target])
	if endpoint == "" {
		return nil, nil, errors.New("缺少 services.base-auth 配置")
	}
	if cert == nil {
		cert = c.GetGrpcClientTls()
	}
	conn, err := rpcclient.ConnectWithConfig(endpoint, c, target,
		rpcclient.WithClientTLS(cert), rpcclient.WithCallerService(workload),
		rpcclient.WithDialOptions(grpc.WithDisableRetry(), grpc.WithUnaryInterceptor(directoryContext)),
	)
	if err != nil {
		// SDK 的底层文件错误可能含密钥路径。
		return nil, nil, errors.New("无法初始化 Auth 客户端，请检查目标地址和双向 TLS 配置")
	}
	return auth.NewAuthInternalServiceClient(conn), func() { _ = conn.Close() }, nil
}

// 在 SDK 注入本跳工作负载和追踪信息之前，移除入站人员、租户及显式出站头。
// 保留原上下文的链路、取消和截止时间，资源归属只由受信目录及契约参数决定。
func directoryContext(ctx context.Context, method string, req, reply any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	ctx = km.NewServerContext(ctx, nil)
	ctx = km.NewClientContext(ctx, nil)
	ctx = metadata.NewOutgoingContext(ctx, nil)
	ctx = baggage.ContextWithoutBaggage(ctx)
	return invoke(ctx, method, req, reply, conn, opts...)
}
