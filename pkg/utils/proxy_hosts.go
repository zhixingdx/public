package utils

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// TrustedProxyHosts 仅允许由部署方控制、能直接解析为网关实例地址的 DNS 名称。
// 不接受通配符、端口、IP 或来自 HTTP 请求的名称。
type TrustedProxyHosts []string

func (hosts *TrustedProxyHosts) UnmarshalJSON(data []byte) error {
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		return fmt.Errorf("extra.trustedProxyHosts: %w", err)
	}
	if len(names) > 8 {
		return fmt.Errorf("extra.trustedProxyHosts 最多允许 8 个网关名称")
	}
	for i, name := range names {
		if !ValidProxyName(name) {
			return fmt.Errorf("extra.trustedProxyHosts[%d] 必须为网关 DNS 名称", i)
		}
	}
	*hosts = names
	return nil
}

// ValidProxyName 只接受由部署配置指定的网关 DNS 名称。
func ValidProxyName(name string) bool {
	name = strings.TrimSuffix(name, ".")
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			allowed := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
			if !allowed {
				return false
			}
		}
	}
	return true
}

type proxyHostsKey struct{}

// Filter 仅传递服务端配置。普通业务请求不产生 DNS 查询。
func (hosts TrustedProxyHosts) Filter(next http.Handler) http.Handler {
	if len(hosts) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyHostsKey{}, hosts)))
	})
}

// resolve 每次需要来源时按连接地址族解析网关，避免保留已回收的容器地址。
// 并行查询共享超时。某个名称失败时不授予它信任，其他已确认地址仍有效。
func (hosts TrustedProxyHosts) resolve(ctx context.Context, peer netip.Addr) TrustedProxyCIDRs {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	network := "ip6"
	if peer.Is4() {
		network = "ip4"
	}
	results := make(chan []netip.Addr, len(hosts))
	for _, host := range hosts {
		go func() {
			addrs, err := net.DefaultResolver.LookupNetIP(ctx, network, host)
			if err != nil {
				addrs = nil
			}
			results <- addrs
		}()
	}
	var trusted TrustedProxyCIDRs
	for range hosts {
		select {
		case addrs := <-results:
			for _, addr := range addrs {
				addr = addr.Unmap()
				if isSourceAddress(addr) {
					trusted = append(trusted, netip.PrefixFrom(addr, addr.BitLen()))
				}
			}
		case <-ctx.Done():
			return trusted
		}
	}
	return trusted
}

// SingleSource 适用于由最后一跳网关覆盖写入单个终端地址的专用入口。
// 无法确认网关或来源时返回无效地址，调用方须拒绝请求，不能回退到共享网关地址。
func (trusted TrustedProxyCIDRs) SingleSource(r *http.Request, header string) netip.Addr {
	values := r.Header.Values(header)
	if len(values) != 1 {
		return netip.Addr{}
	}
	source, err := netip.ParseAddr(values[0])
	if err != nil || source.Zone() != "" || !isSourceAddress(source.Unmap()) {
		return netip.Addr{}
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || remote.Addr().Zone() != "" {
		return netip.Addr{}
	}
	peer := remote.Addr().Unmap()
	if !isSourceAddress(peer) || !trusted.contains(peer) {
		return netip.Addr{}
	}
	return source.Unmap()
}

// AcceptsPeer 仅按本跳 TCP 连接与部署登记的实例 DNS 校验，不信任客户端转发链。
func (hosts TrustedProxyHosts) AcceptsPeer(r *http.Request) bool {
	if len(hosts) == 0 || r == nil {
		return false
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || remote.Addr().Zone() != "" {
		return false
	}
	peer := remote.Addr().Unmap()
	return isSourceAddress(peer) && hosts.resolve(r.Context(), peer).contains(peer)
}
