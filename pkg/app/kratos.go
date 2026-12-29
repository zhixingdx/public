// Package app kratos.go
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/config"
	"github.com/go-kratos/kratos/v3/config/file"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/go-kratos/kratos/v3/transport/grpc"
	"github.com/go-kratos/kratos/v3/transport/http"
	conf "github.com/zhixingdx/public/api/config/v1"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/secret/credentialref"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	defaultStopTimeout     = 20 * time.Second
	defaultInboundOverhead = 5 * time.Second
	maxDefaultInboundDrain = 10 * time.Second
)

func isNilServer(srv transport.Server) bool {
	if srv == nil {
		return true
	}
	rv := reflect.ValueOf(srv)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// CollectServers 过滤 nil 与 typed-nil 指针，将 gRPC、HTTP 及后台 Worker（原生实现 transport.Server）合并为 Kratos Server 列表。
func CollectServers(gs *grpc.Server, hss []*http.Server, extras ...transport.Server) []transport.Server {
	servers := make([]transport.Server, 0, len(hss)+1+len(extras))
	for _, s := range hss {
		if s != nil {
			servers = append(servers, s)
		}
	}
	if gs != nil {
		servers = append(servers, gs)
	}
	for _, extra := range extras {
		if !isNilServer(extra) {
			servers = append(servers, extra)
		}
	}
	return servers
}

func maxWorkerStopTimeout(c *conf.Config) time.Duration {
	var maxWait time.Duration
	for _, w := range c.GetWorkflow().GetWorkers() {
		if d := time.Duration(w.GetWorkerStopTimeout()) * time.Millisecond; d > maxWait {
			maxWait = d
		}
	}
	return maxWait
}

// 预留应用资源回收和遥测刷新时间。显式配置较长的 Worker 排空时间时，部署也需相应延长退出宽限期。
func stopTimeout(c *conf.Config) time.Duration {
	return max(defaultStopTimeout, maxWorkerStopTimeout(c)+defaultInboundOverhead)
}

// shutdownGate 协调两阶段优雅停机：先排空所有对外网络监听器（HTTP/gRPC），再停止后台 Worker 与常驻协程，
// 同时为第一阶段设置封顶预算，防止慢连接饿死第二阶段 Worker 排空。
type shutdownGate struct {
	remaining     atomic.Int32
	inboundDone   chan struct{}
	workerReserve time.Duration

	deadlineOnce  sync.Once
	stageDeadline chan struct{}
	stageTimer    *time.Timer
	budget        time.Duration
}

func newShutdownGate(inboundCount int, workerReserve time.Duration) *shutdownGate {
	g := &shutdownGate{
		inboundDone:   make(chan struct{}),
		stageDeadline: make(chan struct{}),
		workerReserve: workerReserve,
	}
	g.remaining.Store(int32(inboundCount))
	return g
}

func (g *shutdownGate) computeInboundBudget(stopCtx context.Context) time.Duration {
	deadline, ok := stopCtx.Deadline()
	if !ok {
		return maxDefaultInboundDrain
	}
	total := time.Until(deadline)
	if total <= 0 {
		return 0
	}
	if g.workerReserve > 0 && total > g.workerReserve {
		return total - g.workerReserve
	}
	return min(maxDefaultInboundDrain, total/2)
}

func (g *shutdownGate) ensureStageTimer(stopCtx context.Context) time.Duration {
	g.deadlineOnce.Do(func() {
		g.budget = g.computeInboundBudget(stopCtx)
		if g.budget <= 0 {
			close(g.stageDeadline)
			return
		}
		g.stageTimer = time.AfterFunc(g.budget, func() {
			close(g.stageDeadline)
		})
	})
	return g.budget
}

func (g *shutdownGate) markInboundStopped() {
	if g.remaining.Add(-1) == 0 {
		if g.stageTimer != nil {
			g.stageTimer.Stop()
		}
		close(g.inboundDone)
	}
}

func (g *shutdownGate) inboundContext(stopCtx context.Context) (context.Context, context.CancelFunc) {
	budget := g.ensureStageTimer(stopCtx)
	if budget <= 0 {
		ctx, cancel := context.WithCancel(stopCtx)
		cancel()
		return ctx, cancel
	}
	return context.WithTimeout(stopCtx, budget)
}

func (g *shutdownGate) waitForInbound(stopCtx context.Context) {
	g.ensureStageTimer(stopCtx)
	select {
	case <-g.inboundDone:
	case <-g.stageDeadline:
	case <-stopCtx.Done():
	}
}

type inboundGateServer struct {
	transport.Server
	endpointer transport.Endpointer
	gate       *shutdownGate
	doneOnce   sync.Once
}

func (s *inboundGateServer) Endpoint() (*url.URL, error) {
	return s.endpointer.Endpoint()
}

func (s *inboundGateServer) Stop(ctx context.Context) error {
	defer s.doneOnce.Do(s.gate.markInboundStopped)
	inboundCtx, cancel := s.gate.inboundContext(ctx)
	defer cancel()
	return s.Server.Stop(inboundCtx)
}

type backgroundGateServer struct {
	transport.Server
	gate *shutdownGate
}

func (b *backgroundGateServer) Stop(ctx context.Context) error {
	b.gate.waitForInbound(ctx)
	return b.Server.Stop(ctx)
}

func stageServers(active []transport.Server, workerReserve time.Duration) []transport.Server {
	var inbound []transport.Server
	var endpoints []transport.Endpointer
	var background []transport.Server
	for _, srv := range active {
		if ep, ok := srv.(transport.Endpointer); ok {
			inbound = append(inbound, srv)
			endpoints = append(endpoints, ep)
		} else {
			background = append(background, srv)
		}
	}
	if len(inbound) == 0 || len(background) == 0 {
		return active
	}
	gate := newShutdownGate(len(inbound), workerReserve)
	staged := make([]transport.Server, 0, len(active))
	// Kratos 并行启动各 Server，注册顺序不保证就绪先后。入口排空由共享关停屏障保证。
	for _, bg := range background {
		staged = append(staged, &backgroundGateServer{Server: bg, gate: gate})
	}
	for i, in := range inbound {
		staged = append(staged, &inboundGateServer{Server: in, endpointer: endpoints[i], gate: gate})
	}
	return staged
}

// NewServerApp 使用 Kratos 原生 transport.Server 统一托管 HTTP、gRPC 与后台 Worker（如 Temporal Worker），零 panic 返回错误。
// 同时存在网络入口与后台 Worker 时，停机自动分两阶段执行：先排空 HTTP/gRPC 在途请求，再停止后台 Worker。
func NewServerApp(logger log.Logger, conf *conf.Config, servers ...transport.Server) (*kratos.App, error) {
	active := make([]transport.Server, 0, len(servers))
	for _, srv := range servers {
		if !isNilServer(srv) {
			active = append(active, srv)
		}
	}
	if len(active) == 0 {
		return nil, errors.New("请检查配置文件，至少保证启动一个服务监听器或后台 Worker")
	}
	staged := stageServers(active, maxWorkerStopTimeout(conf))
	srvConf := conf.GetServer()
	opts := []kratos.Option{
		kratos.ID(srvConf.GetId()),
		kratos.Name(srvConf.GetName()),
		kratos.Version(srvConf.GetVersion()),
		kratos.Metadata(map[string]string{}),
		kratos.Logger(log.AsSlog(logger)),
		kratos.StopTimeout(stopTimeout(conf)),
	}
	probe, err := newPodProbe(active)
	if err != nil {
		return nil, err
	}
	if probe != nil {
		staged = append(staged, probe)
		opts = append(opts, kratos.AfterStart(probe.afterStart), kratos.BeforeStop(probe.beforeStop))
	}
	return kratos.New(append(opts, kratos.Server(staged...))...), nil
}

// UpdateDefaultConfig 根据启动参数更新配置文件，确保未显式声明 server 节点时仍具备稳定的服务身份供出站调用与可观测信号复用。
func UpdateDefaultConfig(c *conf.Config, id string, name string, version string) *conf.Config {
	if c == nil {
		c = new(conf.Config)
	}
	if c.Server == nil {
		c.Server = new(conf.Server)
	}
	if c.Server.Id == "" {
		c.Server.Id = id
	}
	if c.Server.Name == "" {
		c.Server.Name = name
	}
	serverName := c.Server.Name
	if c.Server.Version == "" {
		c.Server.Version = version
	}
	// 将 server.env 作为可观测性信号环境标识的唯一来源
	serverEnv := c.Server.Env

	if c.Trace != nil {
		if c.Trace.Service == "" {
			c.Trace.Service = serverName
		}
		if c.Trace.Env == "" && serverEnv != "" {
			c.Trace.Env = serverEnv
		}
	}
	if c.Metrics != nil {
		if c.Metrics.Service == "" {
			c.Metrics.Service = serverName
		}
		if c.Metrics.Env == "" && serverEnv != "" {
			c.Metrics.Env = serverEnv
		}
	}

	return c
}

// LoadFileConf 合并配置文件后按完整公共契约加载。服务自有配置保留在 extra 中。
func LoadFileConf(flagconf string) (config.Config, *conf.Config) {
	c := config.New(config.WithSource(file.NewSource(flagconf)))
	if err := c.Load(); err != nil {
		_ = c.Close()
		panic(err)
	}
	var bc conf.Config
	if err := scanConfig(c, &bc); err != nil {
		_ = c.Close()
		panic(fmt.Errorf("读取服务配置失败: %w", err))
	}
	if err := credentialref.ExpandConfig(&bc); err != nil {
		_ = c.Close()
		panic(fmt.Errorf("解析部署凭据失败: %w", err))
	}
	return c, &bc
}

func scanConfig(c config.Config, out *conf.Config) error {
	// Kratos 直接 Scan 到 Proto 会丢弃未知键。取合并后的同一份 JSON 快照，
	// 让错误的证书字段、租户限制及其他未知配置在启动阶段就被发现。
	var raw json.RawMessage
	if err := c.Scan(&raw); err != nil {
		return err
	}
	if err := protojson.Unmarshal(raw, out); err != nil {
		return err
	}

	if out.GetData().GetCache().EffectiveExpirationSeconds() <= 0 {
		return errors.New("data.cache.expirationSeconds 须为正整数")
	}
	for name, w := range out.GetWorkflow().GetWorkers() {
		if min(w.GetStickyScheduleToStartTimeout(), w.GetWorkerStopTimeout(), w.GetDeadlockDetectionTimeout(),
			w.GetMaxHeartbeatThrottleInterval(), w.GetDefaultHeartbeatThrottleInterval()) < 0 {
			return fmt.Errorf("workflow.workers.%s 超时和心跳间隔须为非负毫秒数", name)
		}
	}

	// ProtoJSON 把 null 当作未设置。证书和准入配置都需要区分省略与显式 null。
	var present struct {
		Access         json.RawMessage `json:"grpcAccess"`
		AccessProto    json.RawMessage `json:"grpc_access"`
		ClientTLS      json.RawMessage `json:"grpcClientTls"`
		ClientTLSProto json.RawMessage `json:"grpc_client_tls"`
		Server         struct {
			GRPC map[string]json.RawMessage `json:"grpc"`
		} `json:"server"`
	}
	if err := json.Unmarshal(raw, &present); err != nil {
		return err
	}
	for _, rawAccess := range []json.RawMessage{present.Access, present.AccessProto} {
		if err := conf.ValidateGRPCAccessJSON(rawAccess); err != nil {
			return fmt.Errorf("grpcAccess: %w", err)
		}
	}
	if err := conf.ValidateGRPCListenerJSON(present.Server.GRPC); err != nil {
		return fmt.Errorf("server.grpc.%w", err)
	}
	if present.ClientTLS != nil || present.ClientTLSProto != nil {
		tls := out.GetGrpcClientTls()
		if tls.GetCertFile() == "" || tls.GetKeyFile() == "" || tls.GetCaFile() == "" {
			return errors.New("grpcClientTls 须同时配置 certFile、keyFile 和 caFile")
		}
	}
	if listener := out.GetServer().GetGrpc(); listener != nil && out.GetGrpcAccess() != nil {
		listener.Access = conf.MergeGRPCAccess(out.GetGrpcAccess(), listener.Access)
	}
	// 生产工作负载不能因漏装部署配置而降级为仅按服务头识别调用方。
	env := strings.ToLower(strings.TrimSpace(out.GetServer().GetEnv()))
	switch env {
	case "prod", "production", "prod-base", "production-base", "prod-shared", "production-shared":
		if out.GetGrpcClientTls() == nil {
			return errors.New("生产环境须配置 grpcClientTls")
		}
		if g := out.GetServer().GetGrpc(); g.GetAddr() != "" && (g.GetMtls() == nil || !g.GetAccess().GetEnabled()) {
			return errors.New("生产环境须配置 server.grpc.mtls 并启用 server.grpc.access")
		}
	}
	return nil
}
