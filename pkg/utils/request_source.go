package utils

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	kh "github.com/go-kratos/kratos/v3/transport/http"
)

// TrustedProxyCIDRs 是入口网关专用的代理网段。空名单仅使用连接对端。
type TrustedProxyCIDRs []netip.Prefix

// UnmarshalJSON 在启动时拒绝全网、未指定地址、非规范网段和映射网段。
// IPv4 映射地址在读取时统一转回 IPv4，白名单也应直接配置 IPv4 CIDR。
func (p *TrustedProxyCIDRs) UnmarshalJSON(data []byte) error {
	var prefixes []netip.Prefix
	if err := json.Unmarshal(data, &prefixes); err != nil {
		return fmt.Errorf("extra.trustedProxyCIDRs: %w", err)
	}
	for i, prefix := range prefixes {
		if !prefix.IsValid() || !isSourceAddress(prefix.Addr()) || prefix.Addr().Is4In6() || prefix != prefix.Masked() {
			return fmt.Errorf("extra.trustedProxyCIDRs[%d] 必须为明确的代理网段", i)
		}
	}
	*p = prefixes
	return nil
}

type trustedProxyKey struct{}

// Filter 仅为本监听器注入来源解析策略，不改写原始连接或请求头。
func (p TrustedProxyCIDRs) Filter(next http.Handler) http.Handler {
	if len(p) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), trustedProxyKey{}, p)))
	})
}

// RequestSourceIP 只在可信代理连接上解析 X-Forwarded-For。
// 非 HTTP 的受信内部调用没有终端地址，由安全服务合并到该租户的默认来源。
func RequestSourceIP(ctx context.Context) string {
	req, ok := kh.RequestFromServerContext(ctx)
	if !ok || req == nil {
		return ""
	}
	proxies, _ := ctx.Value(trustedProxyKey{}).(TrustedProxyCIDRs)
	hosts, _ := ctx.Value(proxyHostsKey{}).(TrustedProxyHosts)
	if len(hosts) > 0 && req.Header.Get("X-Forwarded-For") != "" {
		remote, err := netip.ParseAddrPort(req.RemoteAddr)
		if err != nil {
			return ""
		}
		proxies = append(hosts.resolve(ctx, remote.Addr().Unmap()), proxies...)
	}
	return proxies.sourceIP(req)
}

func (p TrustedProxyCIDRs) contains(addr netip.Addr) bool {
	for _, prefix := range p {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func isSourceAddress(addr netip.Addr) bool {
	return addr.IsGlobalUnicast() || addr.IsLoopback() || addr.IsLinkLocalUnicast()
}

func (p TrustedProxyCIDRs) sourceIP(req *http.Request) string {
	remote, err := netip.ParseAddrPort(req.RemoteAddr)
	if err != nil {
		return ""
	}
	peer := remote.Addr().Unmap().WithZone("")
	if !p.contains(peer) {
		return peer.String()
	}
	// 同名头按收包顺序合并。先校验整条链，再跳过右侧可信代理。
	var hops [32]netip.Addr
	n, budget := 0, 4096
	for _, line := range req.Header.Values("X-Forwarded-For") {
		budget -= len(line)
		if budget < 0 {
			return peer.String()
		}
		for field := range strings.SplitSeq(line, ",") {
			addr, err := netip.ParseAddr(strings.Trim(field, " \t"))
			if err != nil || addr.Zone() != "" || n == len(hops) {
				return peer.String()
			}
			addr = addr.Unmap()
			if !isSourceAddress(addr) {
				return peer.String()
			}
			hops[n] = addr
			n++
		}
	}
	for i := n - 1; i >= 0; i-- {
		if !p.contains(hops[i]) {
			return hops[i].String()
		}
	}
	return peer.String()
}
