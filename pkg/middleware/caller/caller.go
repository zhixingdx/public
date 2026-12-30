// Package caller 实现内部 gRPC 调用方工作负载身份校验中间件。
package caller

import (
	"context"
	"net/url"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

// FromContext 返回 SDK 已核验的工作负载完整标识，包含本次请求的合法配置子域。
// 请求头和普通业务上下文不能自行建立工作负载身份。
func FromContext(ctx context.Context) (string, bool) {
	return verifiedWorkload(ctx)
}

// BaseService 提取调用方标识的主服务名（例如将 "base-static:public" 归一为 "base-static"）。
func BaseService(callerID string) string {
	base, _, _ := strings.Cut(callerID, ":")
	return base
}

// Server 在 Kratos 构造业务上下文后复核本跳身份。方法准入只在原生拦截器执行。
// listener 只用于确认当前入口配置了双向认证，身份映射以原生认证结果为准。
func Server(listener *config.ServerItem) middleware.Middleware {
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			id, ok := verifiedWorkload(ctx)
			if listener.GetMtls() == nil || !ok {
				return nil, fault.ErrorUnauthorized("verified workload certificate is required")
			}
			if md, ok := metadata.FromServerContext(ctx); ok {
				vals := md.Values(meta.ServiceIDHeader)
				if len(vals) > 1 || len(vals) == 1 && vals[0] != id {
					return nil, fault.ErrorForbidden("caller service header mismatches workload certificate")
				}
			}
			return next(withServerCaller(ctx, id), req)
		}
	}
}

func withServerCaller(ctx context.Context, callerID string) context.Context {
	if tr, ok := transport.FromServerContext(ctx); ok && tr.RequestHeader() != nil {
		tr.RequestHeader().Set(meta.ServiceIDHeader, callerID)
	}
	md, _ := metadata.FromServerContext(ctx)
	clean := md.Clone()
	clean.Set(meta.ServiceIDHeader, callerID)
	return metadata.NewServerContext(ctx, clean)
}

// verifiedPeerSPIFFEURI 只信任 TLS 已验证链的叶证书，忽略未经验证的 PeerCertificates。
func verifiedPeerSPIFFEURI(ctx context.Context) (*url.URL, error) {
	if ctx == nil {
		return nil, fault.ErrorUnauthorized("peer workload certificate is required")
	}
	p, ok := peer.FromContext(ctx)
	if !ok || p == nil {
		return nil, fault.ErrorUnauthorized("peer workload certificate is required")
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.VerifiedChains) == 0 || len(tlsInfo.State.VerifiedChains[0]) == 0 {
		return nil, fault.ErrorUnauthorized("verified workload certificate chain is required")
	}
	leaf := tlsInfo.State.VerifiedChains[0][0]
	if leaf == nil || len(leaf.URIs) != 1 {
		return nil, fault.ErrorUnauthorized("certificate must contain exactly one SPIFFE URI")
	}
	uri := leaf.URIs[0]
	if uri == nil || uri.Scheme != "spiffe" || uri.Host == "" {
		return nil, fault.ErrorUnauthorized("invalid SPIFFE workload URI")
	}
	return uri, nil
}
