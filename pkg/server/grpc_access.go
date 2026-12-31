package server

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/go-kratos/kratos/v3/transport/grpc"
	"github.com/zhixingdx/public/api/config/v1"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/metrics"
	"github.com/zhixingdx/public/pkg/middleware/caller"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
)

// WithGRPCRegistration 在启动前注册业务方法。所有内部监听器使用 mTLS 与同一份部署准入。
// 只传入本次实际注册的敏感方法，其他方法默认为普通。
func WithGRPCRegistration(register func(*grpc.Server), sensitive ...string) GRPCOption {
	return func(o *grpcBuildOptions) {
		o.registrations = append(o.registrations, register)
		o.sensitive = append(o.sensitive, sensitive...)
	}
}

// WithGRPCWorkloadBindings 只信任部署中逐项登记的完整 SPIFFE URI。
// 绑定仅用于把证书映射为服务主名。SDK 方法权限与业务范围仍需各自核验。
func WithGRPCWorkloadBindings(bindings map[string]string) GRPCOption {
	return func(o *grpcBuildOptions) { o.workloadBindings = bindings }
}

// WithSensitiveMethods 标记启用名单时使用敏感组的方法。支持唯一的方法名或 Service.Method。
// 其余已注册业务方法默认普通，部署配置不能让未注册的方法变成普通方法。
func WithSensitiveMethods(names ...string) GRPCOption {
	return func(o *grpcBuildOptions) {
		o.sensitive = append(o.sensitive, names...)
	}
}

// GRPCMethodAccess 只读复核已登记的完整业务方法和经认证的工作负载主名。
// 仅供已受理的异步任务使用，不负责身份认证、业务授权或租户校验。
type GRPCMethodAccess func(fullMethod, workload string) bool

// WithGRPCMethodAccess 在启动期向后台执行器提供同一监听器的准入判断。
// 启用此选项时强制工作负载认证。监听器编译成功后才调用 bind，返回的判断可并发使用。
func WithGRPCMethodAccess(bind func(GRPCMethodAccess)) GRPCOption {
	return func(o *grpcBuildOptions) {
		o.methodAccess = append(o.methodAccess, bind)
	}
}

// CompileGRPCMethodAccess 供没有入站监听器的独立 Worker 复核已受理的委托。
// desc 必须与对应监听器实际注册的唯一业务服务及方法集合一致。使用合并后的
// access 和相同的敏感方法。与监听器同进程时应优先用 WithGRPCMethodAccess。
func CompileGRPCMethodAccess(policy *config.GrpcAccess, desc *googlegrpc.ServiceDesc, sensitive []string) (GRPCMethodAccess, error) {
	if desc == nil || !protoreflect.FullName(desc.ServiceName).IsValid() || desc.ServiceName == "grpc.health.v1.Health" || len(desc.Methods)+len(desc.Streams) == 0 {
		return nil, fmt.Errorf("须提供已注册的 gRPC 业务服务描述与方法")
	}
	methods := make([]googlegrpc.MethodInfo, 0, len(desc.Methods)+len(desc.Streams))
	for _, method := range desc.Methods {
		methods = append(methods, googlegrpc.MethodInfo{Name: method.MethodName})
	}
	for _, stream := range desc.Streams {
		methods = append(methods, googlegrpc.MethodInfo{Name: stream.StreamName})
	}
	seen := make(map[string]bool, len(methods))
	for _, method := range methods {
		if !protoreflect.Name(method.Name).IsValid() || seen[method.Name] {
			return nil, fmt.Errorf("gRPC 方法 %q 无效或重复", method.Name)
		}
		seen[method.Name] = true
	}
	rules, err := compileGRPCMethods(map[string]googlegrpc.ServiceInfo{desc.ServiceName: {Methods: methods}}, policy, sensitive)
	if err != nil {
		return nil, err
	}
	return (&grpcAccess{rules: rules}).allows, nil
}

type callerSet map[string]bool

func parseCallers(list *structpb.ListValue) (callerSet, error) {
	if list == nil {
		return nil, fmt.Errorf("须为服务名数组")
	}
	names := make([]string, len(list.Values))
	for i, v := range list.Values {
		names[i] = v.GetStringValue()
	}
	if len(names) == 1 && names[0] == "*" {
		return callerSet{"*": true}, nil
	}
	if !caller.ValidWorkloadNames(names) {
		return nil, fmt.Errorf("服务名无效、重复或通配符与服务名混用")
	}
	allowed := make(callerSet, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	return allowed, nil
}

// isAudienceService 识别协议声明的三类面向用户的服务。
func isAudienceService(service string) bool {
	return strings.HasSuffix(service, "PlatformService") || strings.HasSuffix(service, "TenantService") || strings.HasSuffix(service, "MemberService")
}

// grpcMethods 为监听器建立别名索引。受众与内部方法重名时，已有内部策略仍只约束内部方法。
type grpcMethods struct {
	rules    map[string]callerSet
	aliases  map[string]string
	internal map[string]string
}

func (m *grpcMethods) add(service, name string, normal callerSet) {
	path := "/" + service + "/" + name
	m.rules[path] = normal
	if !isAudienceService(service) {
		if m.internal == nil {
			m.internal = make(map[string]string)
		}
		if _, ok := m.internal[name]; ok {
			m.internal[name] = ""
		} else {
			m.internal[name] = path
		}
	}
	short := service[strings.LastIndexByte(service, '.')+1:]
	for _, alias := range []string{name, short + "." + name} {
		if _, ok := m.aliases[alias]; ok {
			m.aliases[alias] = ""
		} else {
			m.aliases[alias] = path
		}
	}
}

func (m *grpcMethods) resolve(alias string, seen map[string]string) (string, error) {
	path, ok := m.aliases[alias]
	if !ok {
		return "", fmt.Errorf("未注册的 gRPC 方法 %q", alias)
	}
	if path == "" {
		path = m.internal[alias]
	}
	if path == "" {
		return "", fmt.Errorf("gRPC 方法 %q 重名，须用唯一的 Service.Method", alias)
	}
	if prior, exists := seen[path]; exists {
		return "", fmt.Errorf("gRPC 方法 %q 和 %q 重复指向 %s", prior, alias, path)
	}
	seen[path] = alias
	return path, nil
}

func compileGRPCMethods(info map[string]googlegrpc.ServiceInfo, policy *config.GrpcAccess, sensitive []string) (map[string]callerSet, error) {
	// 没有生效的准入策略时，独立 Worker 不得继续执行已受理的委托。
	if !policy.GetEnabled() {
		return nil, nil
	}
	m := grpcMethods{rules: make(map[string]callerSet), aliases: make(map[string]string)}
	var normal callerSet
	if v := policy.GetNormal(); v != nil {
		var err error
		normal, err = parseCallers(v)
		if err != nil {
			return nil, fmt.Errorf("normal: %w", err)
		}
	}
	for service, desc := range info {
		if service == "grpc.health.v1.Health" {
			continue
		}
		for _, method := range desc.Methods {
			m.add(service, method.Name, normal)
		}
	}
	var restricted callerSet
	if v := policy.GetSensitive(); v != nil {
		var err error
		restricted, err = parseCallers(v)
		if err != nil {
			return nil, fmt.Errorf("sensitive: %w", err)
		}
	}
	seen := make(map[string]string)
	for _, name := range sensitive {
		path, err := m.resolve(name, seen)
		if err != nil {
			return nil, fmt.Errorf("敏感方法: %w", err)
		}
		m.rules[path] = restricted
	}
	// 特例完整替换所属等级的名单，显式 [] 也必须生效。
	clear(seen)
	for _, name := range slices.Sorted(maps.Keys(policy.GetOverrides())) {
		path, err := m.resolve(name, seen)
		if err != nil {
			return nil, fmt.Errorf("overrides: %w", err)
		}
		override, err := parseCallers(policy.Overrides[name])
		if err != nil {
			return nil, fmt.Errorf("overrides.%s: %w", name, err)
		}
		m.rules[path] = override
	}
	return m.rules, nil
}

type grpcAccess struct {
	domains  *trustDomains
	verifier *caller.WorkloadVerifier
	logger   *slog.Logger
	rules    map[string]callerSet
	denials  metric.Int64Counter
}

// 任一工作负载身份或策略配置均要求验证证书和方法准入。
func requiresWorkloadAuth(conf *config.ServerItem) bool {
	return conf.GetAccess() != nil || conf.GetMtls().GetWorkloadPrefix() != "" || len(conf.GetMtls().GetWorkloadIdentities()) != 0
}

func workloadVerifier(conf *config.ServerItem, bindings map[string]string) (*caller.WorkloadVerifier, error) {
	mtls := conf.GetMtls()
	if mtls == nil {
		return nil, fmt.Errorf("server.grpc.access 需要配置 server.grpc.mtls")
	}
	var verifier *caller.WorkloadVerifier
	var err error
	if bindings != nil {
		verifier, err = caller.NewBoundWorkloadVerifier(mtls.GetWorkloadPrefix(), mtls.GetWorkloadIdentities(), bindings)
	} else {
		verifier, err = caller.NewWorkloadVerifier(mtls.GetWorkloadPrefix(), mtls.GetWorkloadIdentities())
	}
	if err != nil {
		return nil, fmt.Errorf("server.grpc.mtls: %w", err)
	}
	return verifier, nil
}

func newGRPCAccess(conf *config.ServerItem, logger log.Logger, bindings map[string]string) (*grpcAccess, error) {
	verifier, err := workloadVerifier(conf, bindings)
	if err != nil {
		return nil, err
	}
	g := &grpcAccess{verifier: verifier, logger: log.AsSlog(logger)}
	if conf.GetIsMetrics() {
		g.denials, err = metrics.GetMeter(nil).Int64Counter("grpc.server.access.denied")
		if err != nil {
			return nil, err
		}
	}
	return g, nil
}

// 拒绝发生在 Kratos 指标中间件之前。只记录已核验的调用者，不采集请求头和正文。
func (g *grpcAccess) denied(ctx context.Context, method, name, reason string) {
	g.logger.WarnContext(ctx, "gRPC 准入拒绝", "method", method, "caller", name, "reason", reason)
	if g.denials != nil {
		g.denials.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
	}
}

func (g *grpcAccess) allows(method, name string) bool {
	allowed := g.rules[method]
	return (allowed["*"] || allowed[name]) && caller.ValidWorkloadNames([]string{name})
}

func isStandardHealthMethod(method string) bool {
	return method == "/grpc.health.v1.Health/Check" || method == "/grpc.health.v1.Health/Watch"
}

func (g *grpcAccess) authorize(ctx context.Context, method string) (context.Context, error) {
	verified, name, err := g.verifier.Authenticate(ctx)
	if err != nil {
		g.denied(ctx, method, "", "identity")
		return nil, err
	}
	if isStandardHealthMethod(method) {
		return verified, nil
	}
	// 只认启动时编译的完整路径。后注册的方法、框架管理方法一律拒绝。
	if !g.domains.allows(ctx, method) || !g.allows(method, name) {
		g.denied(ctx, method, name, "policy")
		return nil, status.Error(codes.PermissionDenied, "caller service is not permitted")
	}
	return verified, nil
}

func (g *grpcAccess) unary(ctx context.Context, req any, info *googlegrpc.UnaryServerInfo, next googlegrpc.UnaryHandler) (any, error) {
	ctx, err := g.authorize(ctx, info.FullMethod)
	if err != nil {
		return nil, err
	}
	return next(ctx, req)
}

type verifiedStream struct {
	googlegrpc.ServerStream
	ctx context.Context
}

func (s *verifiedStream) Context() context.Context { return s.ctx }

func (g *grpcAccess) stream(srv any, stream googlegrpc.ServerStream, info *googlegrpc.StreamServerInfo, next googlegrpc.StreamHandler) error {
	ctx, err := g.authorize(stream.Context(), info.FullMethod)
	if err != nil {
		return err
	}
	return next(srv, &verifiedStream{ServerStream: stream, ctx: ctx})
}
