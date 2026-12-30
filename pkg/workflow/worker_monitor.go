package workflow

import (
	"context"
	"sync"
	"sync/atomic"

	"go.temporal.io/sdk/worker"
)

// workerMonitor 协调 SDK 致命错误自动停机和宿主主动停机。SDK Stop 不允许并发调用。
type workerMonitor struct {
	worker.PluginBase
	once        sync.Once
	fatal       chan error
	stopStarted atomic.Bool
	entered     chan struct{}
	drained     chan struct{}
}

// install 在创建 Worker 前接入首错通知，保留原回调和调用方插件顺序。
func (m *workerMonitor) install(opts *worker.Options) {
	m.fatal = make(chan error, 1)
	m.entered = make(chan struct{})
	m.drained = make(chan struct{})
	previous := opts.OnFatalError
	opts.Plugins = append([]worker.Plugin{m}, opts.Plugins...)
	opts.OnFatalError = func(err error) {
		m.once.Do(func() {
			manual := m.stopStarted.Swap(true)
			m.fatal <- err
			if previous != nil {
				previous(err)
			}
			if manual {
				// SDK 在回调返回后检查停止标志并尝试 Stop。主动停机抢先时等其进入停止钩子，
				// 此时 SDK 已关闭停止信号，不会二次关闭。不能等待排空完成，轮询协程本身也要退出。
				<-m.entered
			}
		})
	}
}

// Name 标记仅用于生命周期协调的 SDK 插件。
func (*workerMonitor) Name() string { return "pivot-worker-lifecycle" }

// StopWorker 记录 SDK 已进入停机以及下游工作真正排空的两个时点。
func (m *workerMonitor) StopWorker(ctx context.Context, opts worker.PluginStopWorkerOptions, next func(context.Context, worker.PluginStopWorkerOptions)) {
	close(m.entered)
	next(ctx, opts)
	close(m.drained)
}

// stop 在致命回调先到时由 SDK 发起停机，宿主只等排空再释放客户端。
func (m *workerMonitor) stop(w worker.Worker) {
	if !m.stopStarted.Swap(true) {
		w.Stop()
		return
	}
	<-m.drained
}
