package caller

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/audit"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc/metadata"
)

// WorkloadVerifier 根据项目的 SPIFFE 信任范围校验每次入站调用。构造后只读，可并发使用。
type WorkloadVerifier struct {
	prefix    string
	byURI     map[string]string
	overrides map[string]bool
}

// 保存原生拦截器认证时的完整调用方标识，仅对同一请求的已验证证书有效，不经 metadata 传播。
type verifiedServiceKey struct{ uri *url.URL }

const (
	trustDomainLabel = `[a-z0-9]([a-z0-9_-]*[a-z0-9])?`
	namespaceLabel   = `[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?`
)

var (
	workloadPrefix = regexp.MustCompile(`^spiffe://` + trustDomainLabel + `(\.` + trustDomainLabel + `)*/(service|workload|ns/` + namespaceLabel + `/sa)/$`)
)

// NewWorkloadVerifier 接受项目唯一前缀（以 /service/、/workload/ 或 /ns/<ns>/sa/ 结尾）
// 和服务名到完整 SPIFFE URI 的映射。显式配置的服务只接受其绑定的 URI。
func NewWorkloadVerifier(prefix string, identities map[string]string) (*WorkloadVerifier, error) {
	if prefix == "" && len(identities) == 0 {
		return nil, fmt.Errorf("必须配置工作负载 SPIFFE 前缀或显式身份映射")
	}
	if prefix != "" && !workloadPrefix.MatchString(prefix) {
		return nil, fmt.Errorf("无效的工作负载 SPIFFE 前缀 %q", prefix)
	}
	v := &WorkloadVerifier{
		prefix:    prefix,
		byURI:     make(map[string]string, len(identities)),
		overrides: make(map[string]bool, len(identities)),
	}
	for service, uri := range identities {
		i := strings.LastIndexByte(uri, '/') + 1
		if !meta.ValidWorkloadName(service) || !workloadPrefix.MatchString(uri[:i]) || !meta.ValidWorkloadName(uri[i:]) {
			return nil, fmt.Errorf("服务 %q 的工作负载身份配置无效", service)
		}
		if _, exists := v.byURI[uri]; exists {
			return nil, fmt.Errorf("工作负载 SPIFFE URI %q 不能绑定多个服务", uri)
		}
		v.byURI[uri] = service
		v.overrides[service] = true
	}
	return v, nil
}

var boundURI = regexp.MustCompile(`^spiffe://` + trustDomainLabel + `(\.` + trustDomainLabel + `)*(/[A-Za-z0-9._-]+)+$`)

// NewBoundWorkloadVerifier 精确绑定受控配置中的证书 URI 与服务主名。
// 多张专证可属于同一服务。未枚举的证书一律拒绝，显式绑定不能推翻项目身份配置。
func NewBoundWorkloadVerifier(prefix string, identities, bindings map[string]string) (*WorkloadVerifier, error) {
	if len(bindings) == 0 {
		return nil, fmt.Errorf("工作负载证书绑定不能为空")
	}
	var project *WorkloadVerifier
	if prefix != "" || len(identities) != 0 {
		var err error
		project, err = NewWorkloadVerifier(prefix, identities)
		if err != nil {
			return nil, err
		}
	}
	verifier := &WorkloadVerifier{byURI: make(map[string]string, len(bindings))}
	for uri, service := range bindings {
		if !meta.ValidWorkloadName(service) || len(uri) > 2048 || !boundURI.MatchString(uri) || strings.Contains(uri+"/", "/./") || strings.Contains(uri+"/", "/../") {
			return nil, fmt.Errorf("工作负载专用证书绑定无效")
		}
		if project != nil {
			if name, ok := project.serviceName(uri); !ok || name != service {
				return nil, fmt.Errorf("服务 %q 的证书绑定与项目信任范围不一致", service)
			}
		}
		verifier.byURI[uri] = service
	}
	return verifier, nil
}

func (v *WorkloadVerifier) serviceName(uri string) (string, bool) {
	if v == nil {
		return "", false
	}
	if service, ok := v.byURI[uri]; ok {
		return service, true
	}
	service, ok := strings.CutPrefix(uri, v.prefix)
	if !ok || v.prefix == "" || !meta.ValidWorkloadName(service) || v.overrides[service] {
		return "", false
	}
	return service, true
}

// Authenticate 每次从当前 gRPC 对端的已验证证书重新认证，供 unary 和 stream 拦截器使用。
// 返回的授权名与审计主体只含主服务名，业务上下文保留调用方的合法配置子域。
func (v *WorkloadVerifier) Authenticate(ctx context.Context) (context.Context, string, error) {
	uri, err := verifiedPeerSPIFFEURI(ctx)
	if err != nil {
		return ctx, "", err
	}
	service, ok := v.serviceName(uri.String())
	if !ok {
		return ctx, "", fault.ErrorForbidden("unrecognized SPIFFE workload URI path")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	callerID := service
	values := md.Get(meta.ServiceIDHeader)
	if len(values) > 1 {
		return ctx, "", fault.ErrorForbidden("multiple caller service headers are not allowed")
	}
	if len(values) == 1 {
		callerID = values[0]
		base := BaseService(callerID)
		if !meta.ValidCallerID(callerID) {
			return ctx, "", fault.ErrorForbidden("invalid caller service header")
		}
		if base != service {
			return ctx, "", fault.ErrorForbidden("caller service header mismatches workload certificate")
		}
	}

	// FromIncomingContext 返回副本。先写回原生 gRPC 上下文，供稍后才构造的 Kratos transport 读取。
	if md == nil {
		md = metadata.MD{}
	}
	md.Set(meta.ServiceIDHeader, callerID)
	ctx = metadata.NewIncomingContext(ctx, md)
	ctx = withServerCaller(ctx, callerID)
	ctx = context.WithValue(ctx, verifiedServiceKey{uri}, callerID)
	return audit.WithServiceActor(ctx, service), service, nil
}

// WorkloadFromContext 返回 SDK 通过本次对端工作负载证书认证的主服务名。
// 不从请求头或未接入工作负载认证的旧监听器推断身份。
func WorkloadFromContext(ctx context.Context) (string, bool) {
	id, ok := verifiedWorkload(ctx)
	if !ok {
		return "", false
	}
	return BaseService(id), true
}

func verifiedWorkload(ctx context.Context) (string, bool) {
	uri, err := verifiedPeerSPIFFEURI(ctx)
	if err != nil {
		return "", false
	}
	id, ok := ctx.Value(verifiedServiceKey{uri}).(string)
	return id, ok && id != ""
}
