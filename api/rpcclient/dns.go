package rpcclient

import (
	"time"

	"google.golang.org/grpc"
	_ "google.golang.org/grpc/balancer/roundrobin"
	"google.golang.org/grpc/resolver"
)

// dnsOptions 限于当前 ClientConn。原生解析器负责 IPv4、IPv6、退避及地址格式。
// 禁用 DNS TXT 下发的策略，避免覆盖轮询或为非幂等操作打开重试。
func dnsOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithResolvers(refreshDNS{resolver.Get("dns")}),
		grpc.WithLocalDNSResolution(),
		grpc.WithDisableServiceConfig(),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"round_robin":{}}]}`),
	}
}

type refreshDNS struct{ resolver.Builder }

// Build 在连接离开 IDLE 时调用。仅在连接活跃时请求刷新，间隔与 gRPC 原生最小间隔一致。
func (b refreshDNS) Build(target resolver.Target, cc resolver.ClientConn, opts resolver.BuildOptions) (resolver.Resolver, error) {
	r, err := b.Builder.Build(target, cc, opts)
	if err != nil {
		return nil, err
	}
	d := &dnsWatch{Resolver: r, stop: make(chan struct{}), done: make(chan struct{})}
	go d.refresh()
	return d, nil
}

type dnsWatch struct {
	resolver.Resolver
	stop, done chan struct{}
}

func (d *dnsWatch) refresh() {
	defer close(d.done)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			d.ResolveNow(resolver.ResolveNowOptions{})
		case <-d.stop:
			return
		}
	}
}

func (d *dnsWatch) Close() {
	close(d.stop)
	<-d.done
	d.Resolver.Close()
}
