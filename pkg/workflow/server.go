package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/v3/transport"
	"github.com/zhixingdx/public/api/config/v1"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/worker"
)

// DefaultDialTimeout 是连接 Temporal Frontend 的默认启动握手超时。
const DefaultDialTimeout = 15 * time.Second

var (
	_ transport.Server = (*WorkerServer)(nil)
	_ transport.Server = (*BackgroundServer)(nil)
)

// BuildClientOptions 构造包含服务配置、统一结构化日志与 OpenTelemetry 追踪拦截器的 Temporal Client 选项。
func BuildClientOptions(c *config.Config, logger log.Logger) (client.Options, error) {
	opts := GetTemporalClientOptions(c)
	if logger != nil {
		opts.Logger = GetTemporalLogger(log.NewHelper(log.With(logger, "layer", "temporal")))
	}
	tracingInterceptor, err := opentelemetry.NewTracingInterceptor(opentelemetry.TracerOptions{})
	if err != nil {
		return client.Options{}, fmt.Errorf("初始化 Temporal OpenTelemetry 拦截器失败: %w", err)
	}
	opts.Interceptors = append(opts.Interceptors, tracingInterceptor)
	return opts, nil
}

// DialTemporalClient 使用默认 15s 超时建立带追踪与统一日志的 Temporal Client，避免无超时 client.Dial 卡死启动。
func DialTemporalClient(ctx context.Context, c *config.Config, logger log.Logger) (client.Client, func(), error) {
	opts, err := BuildClientOptions(c, logger)
	if err != nil {
		return nil, nil, err
	}
	dialCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := dialCtx.Deadline(); !hasDeadline {
		dialCtx, cancel = context.WithTimeout(dialCtx, DefaultDialTimeout)
		defer cancel()
	}
	conn, err := client.DialContext(dialCtx, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("连接 Temporal 失败: %w", err)
	}
	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(conn.Close)
	}
	return conn, cleanup, nil
}

// NewLazyTemporalClient 创建惰性建连的带追踪 Temporal Client（适用于允许无 Temporal 降级启动的服务）。
func NewLazyTemporalClient(c *config.Config, logger log.Logger) (client.Client, func(), error) {
	opts, err := BuildClientOptions(c, logger)
	if err != nil {
		return nil, nil, err
	}
	conn, err := client.NewLazyClient(opts)
	if err != nil {
		return nil, nil, fmt.Errorf("创建惰性 Temporal 客户端失败: %w", err)
	}
	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(conn.Close)
	}
	return conn, cleanup, nil
}

// ResolveTaskQueue 解析服务的 Temporal 任务队列名，未显式配置 server.name 时回退到 fallbackQueue。
func ResolveTaskQueue(c *config.Config, fallbackQueue string) string {
	if name := strings.TrimSpace(c.GetServer().GetName()); name != "" {
		return name
	}
	return strings.TrimSpace(fallbackQueue)
}

// WorkerServer 实现 Kratos 原生 transport.Server，由 Kratos App 统一托管 Temporal Worker 的启动、信号监听与优雅排水停机。
type WorkerServer struct {
	worker      worker.Worker
	client      client.Client
	taskQueue   string
	beforeStart []func(context.Context) error
	afterStop   []func()
	shutdown    shutdown
	monitor     workerMonitor

	mu        sync.Mutex
	stopping  bool
	cancel    context.CancelFunc
	startDone chan struct{}
	started   bool // 在关闭 startDone 前写入，Stop 等待该通知后才读取。
}

// WorkerServerOption 配置 WorkerServer 的附加生命周期动作。
type WorkerServerOption func(*WorkerServer)

// WithWorkerBeforeStart 在 Worker.Start 之前执行带超时的前置钩子（如 EnsureSchedulesContext）。
func WithWorkerBeforeStart(fn func(context.Context) error) WorkerServerOption {
	return func(s *WorkerServer) {
		if fn != nil {
			s.beforeStart = append(s.beforeStart, fn)
		}
	}
}

// WithWorkerAfterStop 在 Worker.Stop 排水完成后顺序执行的清理回调（如关闭专用 Temporal Client，保证先停 Worker 再关 Client）。
func WithWorkerAfterStop(fns ...func()) WorkerServerOption {
	return func(s *WorkerServer) {
		s.afterStop = append(s.afterStop, fns...)
	}
}

// NewWorkerServer 创建实现 Kratos transport.Server 的 Temporal Worker 托管实例。
func NewWorkerServer(
	temporalClient client.Client,
	taskQueue string,
	workerOpts worker.Options,
	register func(worker.Worker),
	opts ...WorkerServerOption,
) *WorkerServer {
	srv := &WorkerServer{client: temporalClient, taskQueue: taskQueue}
	srv.monitor.install(&workerOpts)
	w := worker.New(temporalClient, taskQueue, workerOpts)
	if register != nil {
		register(w)
	}
	srv.worker = w
	for _, opt := range opts {
		if opt != nil {
			opt(srv)
		}
	}
	return srv
}

// Start 的父上下文可能在 Kratos 调用 Stop 后仍然有效，必须能独立停止。
func (s *WorkerServer) Start(ctx context.Context) error {
	if s == nil || s.worker == nil {
		return nil
	}
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return nil
	}
	if s.startDone != nil {
		s.mu.Unlock()
		return fmt.Errorf("同一个 Temporal Worker 不能重复启动")
	}
	run, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.startDone = make(chan struct{})
	s.mu.Unlock()
	defer cancel()

	err := s.startWorker(run)
	s.started = err == nil
	close(s.startDone)
	if err != nil {
		return err
	}
	select {
	case err := <-s.monitor.fatal:
		return fmt.Errorf("任务队列 %s 的 Temporal Worker 运行中停止: %w", s.taskQueue, err)
	case <-run.Done():
		s.mu.Lock()
		s.stopping = true
		s.mu.Unlock()
		return nil
	}
}

// WorkerReady 仅在前置任务和 Worker.Start 均成功，且尚未失效或排空时允许当前实例接流。
func (s *WorkerServer) WorkerReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.startDone:
		return s.started && !s.stopping && !s.monitor.stopStarted.Load()
	default:
		return false
	}
}

func (s *WorkerServer) startWorker(ctx context.Context) error {
	for _, before := range s.beforeStart {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := before(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.worker.Start()
}

// shutdown 将一次性排空和每位调用方各自的等待期限分开。SDK Stop 本身不接收 context。
type shutdown struct {
	once sync.Once
	done chan struct{}
}

func (s *shutdown) wait(ctx context.Context, drain func(), after []func()) error {
	s.once.Do(func() {
		s.done = make(chan struct{})
		go func() {
			defer close(s.done)
			drain()
			for _, fn := range after {
				if fn != nil {
					fn()
				}
			}
		}()
	})
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop 先阻止启动并取消前置钩子，等待超时后仍由同一个排空任务回收资源。
func (s *WorkerServer) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.stopping = true
	cancel, ready := s.cancel, s.startDone
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return s.shutdown.wait(ctx, func() {
		if ready != nil {
			<-ready
			if s.started {
				s.monitor.stop(s.worker)
			}
		}
	}, s.afterStop)
}

// BackgroundServer 将任意遵循 Context 退出的常驻后台协程封装为原生 Kratos transport.Server。
type BackgroundServer struct {
	run       func(context.Context) error
	afterStop []func()
	cancel    context.CancelFunc
	done      chan struct{}
	mu        sync.Mutex
	stopping  bool
	shutdown  shutdown
}

// NewBackgroundServer 创建由 Kratos App 托管生命周期的后台协程服务。
func NewBackgroundServer(run func(context.Context) error, afterStop ...func()) *BackgroundServer {
	return &BackgroundServer{
		run:       run,
		afterStop: afterStop,
		done:      make(chan struct{}),
	}
}

// Start 运行后台循环直至上下文取消或返回致命错误。
func (b *BackgroundServer) Start(ctx context.Context) error {
	if b == nil || b.run == nil {
		return nil
	}
	b.mu.Lock()
	if b.stopping {
		b.mu.Unlock()
		return nil
	}
	if b.cancel != nil {
		b.mu.Unlock()
		return fmt.Errorf("同一个后台服务不能重复启动")
	}
	runCtx, cancel := context.WithCancel(ctx)
	b.cancel = cancel
	b.mu.Unlock()
	defer cancel()
	defer close(b.done)
	return b.run(runCtx)
}

// Stop 触发后台循环退出并等待其完全结束后再执行资源回收。
func (b *BackgroundServer) Stop(ctx context.Context) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	b.stopping = true
	cancel := b.cancel
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return b.shutdown.wait(ctx, func() {
		if cancel != nil {
			<-b.done
		}
	}, b.afterStop)
}
