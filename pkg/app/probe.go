package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/transport"
)

// workerReadiness 仅读取受宿主管理的必要 Worker 的本地状态。可降级的后台服务自行恢复。
type workerReadiness interface{ WorkerReady() bool }

// podProbe 不实现 Endpointer，避免被 Kratos 当作业务服务注册。
type podProbe struct {
	server   *http.Server
	ports    []string
	workers  []workerReadiness
	started  atomic.Bool
	draining atomic.Bool
}

// newPodProbe 仅由部署显式启用。探针与业务端口分离，不依赖租户、凭据和外部服务。
func newPodProbe(servers []transport.Server) (*podProbe, error) {
	raw, ok := os.LookupEnv("PIVOT_PROBE_PORT")
	required, declared := os.LookupEnv("PIVOT_REQUIRED_PORTS")
	if !ok && !declared {
		return nil, nil
	}
	port, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || port == 0 {
		return nil, errors.New("PIVOT_PROBE_PORT 必须为有效端口")
	}
	p := &podProbe{ports: strings.Split(required, ",")}
	seen := map[uint64]bool{port: true}
	for _, value := range p.ports {
		n, err := strconv.ParseUint(value, 10, 16)
		if err != nil || n == 0 || seen[n] {
			return nil, errors.New("PIVOT_REQUIRED_PORTS 必须声明非空且不冲突的业务端口")
		}
		seen[n] = true
	}
	for _, server := range servers {
		if w, ok := server.(workerReadiness); ok {
			p.workers = append(p.workers, w)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /startupz", p.check)
	mux.HandleFunc("GET /readyz", p.check)
	p.server = &http.Server{Addr: ":" + raw, Handler: mux, ReadHeaderTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 10 * time.Second}
	return p, nil
}

// check 启动和接流均要求所有必要 Worker 完成启动。无论外部依赖状态如何，存活只检查进程响应。
func (p *podProbe) check(w http.ResponseWriter, _ *http.Request) {
	if !p.started.Load() || p.draining.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	for _, worker := range p.workers {
		if !worker.WorkerReady() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// afterStart 在 Kratos 已解析业务监听地址并派发全部服务后开放启动检查。
func (p *podProbe) afterStart(context.Context) error { p.started.Store(true); return nil }

// beforeStop 先撤销就绪状态，停止和启动并发时也不能重新接流。
func (p *podProbe) beforeStop(context.Context) error { p.draining.Store(true); return nil }

// verifyEndpoints 对照 Kratos 解析并绑定的业务监听。仅声明容器端口不能证明实际运行了对应服务。
func (p *podProbe) verifyEndpoints(endpoints []string) error {
	bound := make(map[string]bool, len(endpoints))
	for _, addr := range endpoints {
		u, err := url.Parse(addr)
		if err != nil || u.Port() == "" {
			continue
		}
		bound[u.Port()] = true
	}
	for _, port := range p.ports {
		if !bound[port] {
			return fmt.Errorf("缺少部署要求的业务监听端口 %s", port)
		}
	}
	return nil
}

// Start 在宿主生命周期中核对本实例的业务监听。失败时交给 Kratos 统一停止已启动的服务。
func (p *podProbe) Start(ctx context.Context) error {
	instance, ok := kratos.FromContext(ctx)
	if !ok {
		return errors.New("探针未绑定 Kratos 实例")
	}
	if err := p.verifyEndpoints(instance.Endpoint()); err != nil {
		return err
	}
	if err := p.server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Stop 在宿主因后台错误退出且没有执行 BeforeStop 时也立刻撤销就绪。
func (p *podProbe) Stop(ctx context.Context) error {
	p.draining.Store(true)
	return p.server.Shutdown(ctx)
}
