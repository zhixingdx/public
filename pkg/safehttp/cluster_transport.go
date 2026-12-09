package safehttp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ec2MetadataIPv6Prefix = netip.MustParsePrefix("fd00:ec2::/32")
	alibabaMetadataIP     = netip.MustParseAddr("100.100.100.200")
	ipv4BroadcastAddr     = netip.MustParseAddr("255.255.255.255")

	// ErrBlockedAddress 表示目标主机或解析出的 IP 落入受限安全网段。
	ErrBlockedAddress = errors.New("禁止访问受限的云元数据、本地或私网目标地址")
)

type transportConfig struct {
	dialTimeout           time.Duration
	keepAlive             time.Duration
	tlsHandshakeTimeout   time.Duration
	responseHeaderTimeout time.Duration
	idleConnTimeout       time.Duration
	maxIdleConns          int
	maxIdleConnsPerHost   int
	maxConnsPerHost       int
	blockPrivateNetworks  bool
	blockLoopback         bool
	trustedHostCheck      func(host string) bool
	resolver              ipResolver
	dialer                contextDialer
}

// TransportOption 配置安全出站 HTTP Transport。
type TransportOption func(*transportConfig)

// WithBlockPrivateNetworks 阻断 RFC1918 / ULA / CGNAT 等私网与保留网段（适用于访问外部不可信回调或外部存储）。
func WithBlockPrivateNetworks(block bool) TransportOption {
	return func(c *transportConfig) {
		c.blockPrivateNetworks = block
		if block {
			c.blockLoopback = true
		}
	}
}

// WithBlockLoopback 阻断 127.0.0.0/8、::1 与 localhost（默认在集群内网模式下关闭以兼容本地联调，公网模式下开启）。
func WithBlockLoopback(block bool) TransportOption {
	return func(c *transportConfig) {
		c.blockLoopback = block
	}
}

// WithTrustedHostCheck 为显式受信的内部对象存储域名放行私网与回环地址，但始终阻断云元数据（IMDS）与链路本地地址。
func WithTrustedHostCheck(fn func(host string) bool) TransportOption {
	return func(c *transportConfig) {
		c.trustedHostCheck = fn
	}
}

// WithResponseHeaderTimeout 覆盖等待上游响应头的超时上限（传 0 表示由请求 Context 控制）。
func WithResponseHeaderTimeout(d time.Duration) TransportOption {
	return func(c *transportConfig) {
		c.responseHeaderTimeout = d
	}
}

// WithConnectionPool 覆盖连接池并发与空闲上限。
func WithConnectionPool(maxIdle, maxIdlePerHost, maxConnsPerHost int) TransportOption {
	return func(c *transportConfig) {
		if maxIdle > 0 {
			c.maxIdleConns = maxIdle
		}
		if maxIdlePerHost > 0 {
			c.maxIdleConnsPerHost = maxIdlePerHost
		}
		if maxConnsPerHost >= 0 {
			c.maxConnsPerHost = maxConnsPerHost
		}
	}
}

// NewClusterTransport 创建适用于平台配置的下游端点（模型推理、MinIO/S3、Hydra、内网网关）的安全 HTTP Transport：
// 默认禁用环境变量代理（Proxy: nil），在拨号层固定解析出的 IP，并无条件拦截全云厂商元数据（169.254.0.0/16、fe80::/10、
// fd00:ec2::/32、100.100.100.200、metadata.google.internal 及子域）与未指定/多播/广播地址。
func NewClusterTransport(opts ...TransportOption) *http.Transport {
	cfg := transportConfig{
		dialTimeout:           10 * time.Second,
		keepAlive:             30 * time.Second,
		tlsHandshakeTimeout:   10 * time.Second,
		responseHeaderTimeout: 0,
		idleConnTimeout:       90 * time.Second,
		maxIdleConns:          128,
		maxIdleConnsPerHost:   32,
		resolver:              net.DefaultResolver,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.dialer == nil {
		cfg.dialer = &net.Dialer{Timeout: cfg.dialTimeout, KeepAlive: cfg.keepAlive}
	}
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           newGuardedDialContext(cfg),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          cfg.maxIdleConns,
		MaxIdleConnsPerHost:   cfg.maxIdleConnsPerHost,
		MaxConnsPerHost:       cfg.maxConnsPerHost,
		IdleConnTimeout:       cfg.idleConnTimeout,
		TLSHandshakeTimeout:   cfg.tlsHandshakeTimeout,
		ResponseHeaderTimeout: cfg.responseHeaderTimeout,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
}

// NewPublicTransport 创建默认拦截私网、回环及全部云元数据地址的出站 HTTP Transport。
func NewPublicTransport(opts ...TransportOption) *http.Transport {
	merged := append([]TransportOption{WithBlockPrivateNetworks(true)}, opts...)
	return NewClusterTransport(merged...)
}

func newGuardedDialContext(cfg transportConfig) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("解析目标地址失败: %w", err)
		}
		normalized := NormalizeEndpointHost(host)
		if IsBlockedMetadataHost(normalized) {
			return nil, ErrBlockedAddress
		}
		trusted := cfg.trustedHostCheck != nil && cfg.trustedHostCheck(normalized)
		if cfg.blockLoopback && !trusted && strings.EqualFold(normalized, "localhost") {
			return nil, ErrBlockedAddress
		}
		if literalIP, parseErr := netip.ParseAddr(normalized); parseErr == nil {
			if isBlockedDialIP(literalIP, cfg, trusted) {
				return nil, ErrBlockedAddress
			}
			return cfg.dialer.DialContext(ctx, network, net.JoinHostPort(literalIP.Unmap().String(), port))
		}
		if cfg.resolver == nil {
			return nil, errors.New("DNS 解析器未配置")
		}
		records, err := cfg.resolver.LookupIPAddr(ctx, normalized)
		if err != nil {
			return nil, err
		}
		if len(records) == 0 {
			return nil, errors.New("目标主机未解析到可用 IP")
		}
		verified := make([]netip.Addr, 0, len(records))
		for _, rec := range records {
			ip, ok := netip.AddrFromSlice(rec.IP)
			if !ok || isBlockedDialIP(ip, cfg, trusted) {
				return nil, ErrBlockedAddress
			}
			verified = append(verified, ip.Unmap())
		}
		var dialErrors []error
		for _, ip := range verified {
			conn, dialErr := cfg.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			dialErrors = append(dialErrors, dialErr)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
		}
		return nil, fmt.Errorf("连接目标主机失败: %w", errors.Join(dialErrors...))
	}
}

func isBlockedDialIP(ip netip.Addr, cfg transportConfig, trusted bool) bool {
	// 云元数据（IMDS）、链路本地、未指定、多播和广播地址在任何模式下（含受信对象存储域名）均无条件阻断。
	if IsBlockedMetadataOrSpecialIP(ip) {
		return true
	}
	addr := ip.Unmap()
	if trusted {
		return false
	}
	if cfg.blockLoopback && addr.IsLoopback() {
		return true
	}
	if cfg.blockPrivateNetworks {
		return isForbiddenPublicIP(net.IP(addr.AsSlice()))
	}
	return false
}

// NormalizeEndpointHost 规整主机名（去首尾空白、去方括号、转小写并剥离末尾根点）。
func NormalizeEndpointHost(host string) string {
	trimmed := strings.Trim(strings.TrimSpace(host), "[]")
	return strings.TrimSuffix(strings.ToLower(trimmed), ".")
}

// IsBlockedMetadataHost 判断主机名或字面量 IP 是否命中云元数据或保留地址黑名单。
func IsBlockedMetadataHost(host string) bool {
	normalized := NormalizeEndpointHost(host)
	if normalized == "" {
		return true
	}
	if normalized == "metadata.google.internal" || strings.HasSuffix(normalized, ".metadata.google.internal") {
		return true
	}
	if ip, err := netip.ParseAddr(normalized); err == nil {
		return IsBlockedMetadataOrSpecialIP(ip)
	}
	return false
}

// IsBlockedMetadataOrSpecialIP 判断 IP 是否属于云元数据（AWS/GCP/Azure 169.254.0.0/16、AWS IPv6 fd00:ec2::/32、
// 阿里云 100.100.100.200）、链路本地、未指定（0.0.0.0/::）、多播或 IPv4 广播地址。
func IsBlockedMetadataOrSpecialIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	addr := ip.Unmap()
	if addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
		return true
	}
	if addr == alibabaMetadataIP || addr == ipv4BroadcastAddr || ec2MetadataIPv6Prefix.Contains(addr) {
		return true
	}
	if addr.Is4() && addr.As4()[0] == 0 {
		return true
	}
	return false
}

// ValidateEndpointURL 静态校验 HTTP(S) 端点配置格式，拒绝控制字符、内嵌凭据、fragment 与云元数据地址。
func ValidateEndpointURL(rawURL string, disallowPrivateLiteral ...bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || trimmed != rawURL {
		return errors.New("URL 不能为空且不能包含首尾空白")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return errors.New("URL 包含非法控制字符")
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("解析 URL 失败: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return errors.New("仅允许 http 或 https 协议")
	}
	if parsed.User != nil {
		return errors.New("URL 禁止内嵌用户名或密码")
	}
	if parsed.Fragment != "" {
		return errors.New("URL 禁止携带 fragment")
	}
	host := NormalizeEndpointHost(parsed.Hostname())
	if host == "" {
		return errors.New("URL 缺少有效主机名")
	}
	if portText := parsed.Port(); portText != "" {
		port, pErr := strconv.Atoi(portText)
		if pErr != nil || port < 1 || port > 65535 {
			return errors.New("URL 端口超出合法范围")
		}
	}
	if IsBlockedMetadataHost(host) {
		return ErrBlockedAddress
	}
	if len(disallowPrivateLiteral) > 0 && disallowPrivateLiteral[0] {
		if strings.EqualFold(host, "localhost") {
			return ErrBlockedAddress
		}
		if ip := net.ParseIP(host); ip != nil && isForbiddenPublicIP(ip) {
			return ErrBlockedAddress
		}
	}
	return nil
}
