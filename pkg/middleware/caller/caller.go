// Package caller 实现内部 gRPC 调用方工作负载身份校验中间件（支持受信内网与 SPIFFE X.509 mTLS 双模无缝切换）。
package caller

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/audit"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

type callerKey struct{}

// Options 配置内部 gRPC 调用方身份校验与授权策略。
type Options struct {
	allowed    []string
	skipOps    []string
	identities map[string]string
}

// Option 自定义调用方身份校验中间件行为。
type Option func(*Options)

// WithAllowed 限制允许调用当前 gRPC 服务的调用方服务名白名单（为空时允许任意格式合法的服务标识）。
func WithAllowed(callers ...string) Option {
	return func(o *Options) {
		for _, c := range callers {
			if trimmed := strings.TrimSpace(c); trimmed != "" {
				o.allowed = append(o.allowed, trimmed)
			}
		}
	}
}

// WithSkipOperations 跳过特定操作的调用方校验（例如健康探针或显式由业务层拒绝的 HTTP 专属方法）。
func WithSkipOperations(operations ...string) Option {
	return func(o *Options) {
		o.skipOps = append(o.skipOps, operations...)
	}
}

// WithSPIFFEIdentities 配置自定义 SPIFFE URI 到服务名的显式映射（未命中时按标准 SPIFFE 路径规则提取）。
func WithSPIFFEIdentities(identities map[string]string) Option {
	return func(o *Options) {
		if len(identities) == 0 {
			return
		}
		o.identities = make(map[string]string, len(identities))
		for k, v := range identities {
			o.identities[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
}

// FromContext 返回当前上下文已通过校验的调用方标识（如 "base-knowledge" 或带配置子域的 "base-static:public"）。
func FromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	v, ok := ctx.Value(callerKey{}).(string)
	if ok && v != "" {
		return v, true
	}
	id, err := meta.GetServiceID(ctx)
	if err != nil {
		return "", false
	}
	return id, true
}

// BaseService 提取调用方标识的主服务名（例如将 "base-static:public" 归一为 "base-static"）。
func BaseService(callerID string) string {
	base, _, _ := strings.Cut(callerID, ":")
	return base
}

var defaultSkipHealthOps = []string{
	"/grpc.health.v1.Health/Check",
	"/grpc.health.v1.Health/Watch",
}

func shouldSkipOperation(ctx context.Context, skipOps []string) bool {
	tr, ok := transport.FromServerContext(ctx)
	if !ok {
		return false
	}
	op := tr.Operation()
	return slices.Contains(defaultSkipHealthOps, op) || slices.Contains(skipOps, op)
}

// BindPeerTLS 在配置 server.grpc.mtls 时强制启用 SPIFFE 对端工作负载证书校验与 x-md-global-service-id 强绑定；
// 未启用 mTLS 的受信内网模式下，若请求携带 x-md-global-service-id 则同样执行唯一性、合法性与白名单校验并绑定审计服务主体，
// 未携带时放行以保留公开 SDK 直连消费者的受信内网兼容行为。
func BindPeerTLS(listener *config.ServerItem, opts ...Option) middleware.Middleware {
	if listener.GetMtls() != nil {
		return Server(listener, opts...)
	}
	cfg := &Options{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if shouldSkipOperation(ctx, cfg.skipOps) {
				return next(ctx, req)
			}
			md, hasMD := metadata.FromServerContext(ctx)
			if !hasMD {
				return next(ctx, req)
			}
			vals := md.Values(meta.ServiceIDHeader)
			if len(vals) == 0 {
				return next(ctx, req)
			}
			if len(vals) > 1 {
				return nil, fault.ErrorForbidden("multiple caller service headers are not allowed")
			}
			callerID := vals[0]
			baseSvc := BaseService(callerID)
			if !meta.ValidTenantID(callerID) || baseSvc == "" {
				return nil, fault.ErrorForbidden("invalid caller service header")
			}
			if len(cfg.allowed) > 0 && !slices.Contains(cfg.allowed, callerID) && !slices.Contains(cfg.allowed, baseSvc) {
				return nil, fault.ErrorForbidden("caller service is not permitted")
			}
			nextCtx := context.WithValue(ctx, callerKey{}, callerID)
			nextCtx = audit.WithServiceActor(nextCtx, baseSvc)
			return next(nextCtx, req)
		}
	}
}

// Server 创建内部 gRPC 调用方身份校验中间件：
//   - 未配置 server.grpc.mtls 时（默认受信内网模式）：校验唯一合法的 x-md-global-service-id；
//   - 配置 server.grpc.mtls 时（零信任证书模式）：从已通过 TLS 1.3 链验证的客户端证书提取唯一 SPIFFE URI 工作负载身份，
//     若请求头同时携带 x-md-global-service-id 则必须属于该证书工作负载（相等或为其 ":<profile>" 子作用域），未携带时自动派生并注入。
func Server(listener *config.ServerItem, opts ...Option) middleware.Middleware {
	cfg := &Options{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	requireMTLS := listener.GetMtls() != nil
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			if shouldSkipOperation(ctx, cfg.skipOps) {
				return next(ctx, req)
			}
			nextCtx, callerID, err := resolveCaller(ctx, requireMTLS, cfg.identities)
			if err != nil {
				return nil, err
			}
			baseSvc := BaseService(callerID)
			if len(cfg.allowed) > 0 && !slices.Contains(cfg.allowed, callerID) && !slices.Contains(cfg.allowed, baseSvc) {
				return nil, fault.ErrorForbidden("caller service is not permitted")
			}
			nextCtx = context.WithValue(nextCtx, callerKey{}, callerID)
			nextCtx = audit.WithServiceActor(nextCtx, baseSvc)
			return next(nextCtx, req)
		}
	}
}

func resolveCaller(ctx context.Context, requireMTLS bool, identities map[string]string) (context.Context, string, error) {
	md, hasMD := metadata.FromServerContext(ctx)
	var headerCaller string
	if hasMD {
		vals := md.Values(meta.ServiceIDHeader)
		if len(vals) > 1 {
			return ctx, "", fault.ErrorForbidden("multiple caller service headers are not allowed")
		}
		if len(vals) == 1 {
			if !meta.ValidTenantID(vals[0]) || BaseService(vals[0]) == "" {
				return ctx, "", fault.ErrorForbidden("invalid caller service header")
			}
			headerCaller = vals[0]
		}
	}
	if !requireMTLS {
		if headerCaller == "" {
			return ctx, "", fault.ErrorForbidden("caller service header is required")
		}
		return ctx, headerCaller, nil
	}
	certService, err := extractPeerSPIFFEService(ctx, identities)
	if err != nil {
		return ctx, "", err
	}
	if headerCaller == "" {
		// mTLS 证书已证明调用方服务身份，自动写回传输头与标准 metadata 供下游透明读取。
		if tr, ok := transport.FromServerContext(ctx); ok && tr.RequestHeader() != nil {
			tr.RequestHeader().Set(meta.ServiceIDHeader, certService)
		}
		var clean metadata.Metadata
		if hasMD {
			clean = md.Clone()
		} else {
			clean = metadata.Metadata{}
		}
		clean.Set(meta.ServiceIDHeader, certService)
		return metadata.NewServerContext(ctx, clean), certService, nil
	}
	if headerCaller != certService && !strings.HasPrefix(headerCaller, certService+":") {
		return ctx, "", fault.ErrorForbidden("caller service header mismatches workload certificate")
	}
	return ctx, headerCaller, nil
}

// extractPeerSPIFFEService 从已通过双向 TLS 验证的对端证书提取 SPIFFE 工作负载服务名。
// 支持 Istio/K8s 标准 spiffe://<domain>/ns/<ns>/sa/<service> 及 SPIRE/OIPivot 标准 spiffe://<domain>/{service,workload}/<service>。
func extractPeerSPIFFEService(ctx context.Context, identities map[string]string) (string, error) {
	p, ok := peer.FromContext(ctx)
	if !ok || p == nil {
		return "", fault.ErrorUnauthorized("peer workload certificate is required")
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.VerifiedChains) == 0 || len(tlsInfo.State.VerifiedChains[0]) == 0 {
		return "", fault.ErrorUnauthorized("verified workload certificate chain is required")
	}
	leaf := tlsInfo.State.VerifiedChains[0][0]
	if len(leaf.URIs) != 1 {
		return "", fault.ErrorUnauthorized("certificate must contain exactly one SPIFFE URI")
	}
	uri := leaf.URIs[0]
	if uri == nil || uri.Scheme != "spiffe" || uri.Host == "" {
		return "", fault.ErrorUnauthorized("invalid SPIFFE workload URI")
	}
	if mapped, exists := identities[uri.String()]; exists && meta.ValidTenantID(mapped) {
		return mapped, nil
	}
	serviceName, ok := parseSPIFFEServicePath(uri)
	if !ok || !meta.ValidTenantID(serviceName) {
		return "", fault.ErrorForbidden("unrecognized SPIFFE workload URI path")
	}
	return serviceName, nil
}

func parseSPIFFEServicePath(uri *url.URL) (string, bool) {
	trimmed := strings.Trim(uri.Path, "/")
	parts := strings.Split(trimmed, "/")
	switch {
	case len(parts) == 4 && parts[0] == "ns" && parts[1] != "" && parts[2] == "sa" && parts[3] != "":
		return parts[3], true
	case len(parts) == 2 && (parts[0] == "service" || parts[0] == "workload") && parts[1] != "":
		return parts[1], true
	default:
		return "", false
	}
}
