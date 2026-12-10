package safehttp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestPrivateTargetsRequireHostAndCIDR 验证域名与地址必须同时命中，且本机、元数据和混合恶意解析始终被拒绝。
func TestPrivateTargetsRequireHostAndCIDR(t *testing.T) {
	policy, err := parsePrivateTargets(map[string][]string{"www.qdedu.net": {"172.16.21.80/32"}})
	require.NoError(t, err)
	for _, tc := range []struct {
		host    string
		ips     []string
		allowed bool
	}{
		{"www.qdedu.net", []string{"172.16.21.80"}, true},
		{"WWW.QDEDU.NET.", []string{"172.16.21.80"}, true},
		{"other.example", []string{"172.16.21.80"}, false},
		{"www.qdedu.net", []string{"172.16.21.81"}, false},
		{"www.qdedu.net", []string{"172.16.21.80", "10.0.0.1"}, false},
		{"www.qdedu.net", []string{"127.0.0.1"}, false},
		{"www.qdedu.net", []string{"169.254.169.254"}, false},
		{"public.example", []string{"93.184.216.34"}, true},
	} {
		resolver := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			var ips []net.IPAddr
			for _, ip := range tc.ips {
				ips = append(ips, net.IPAddr{IP: net.ParseIP(ip)})
			}
			return ips, nil
		})
		_, err := resolvePublicIPs(context.Background(), tc.host, resolver, policy)
		if tc.allowed {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
}

// TestPrivateTargetsRejectInvalidConfig 验证非法配置在构造客户端时失败，不静默降级或放宽范围。
func TestPrivateTargetsRejectInvalidConfig(t *testing.T) {
	for _, targets := range []map[string][]string{
		{"*.qdedu.net": {"172.16.21.80/32"}}, {"http://www.qdedu.net": {"172.16.21.80/32"}},
		{"172.16.21.80": {"172.16.21.80/32"}}, {"www.qdedu.net": {}},
		{"www.qdedu.net": {"bad"}}, {"www.qdedu.net": {"0.0.0.0/0"}},
		{"www.qdedu.net": {"127.0.0.0/8"}}, {"www.qdedu.net": {"169.254.0.0/16"}},
		{"www.qdedu.net": {"172.16.0.0/8"}}, {"www.qdedu.net": {"192.168.0.0/8"}},
		{"www.qdedu.net": {"::/0"}}, {"www.qdedu.net": {"::ffff:172.16.21.80/128"}},
	} {
		_, err := NewPublicClientWithPrivateTargets(time.Second, targets)
		require.Error(t, err)
	}
	_, err := NewPublicClientWithPrivateTargets(time.Second, nil)
	require.NoError(t, err)
	_, err = NewPublicClientWithPrivateTargets(time.Second, map[string][]string{"oauth.example": {"fd00::/8"}})
	require.NoError(t, err)
}

// TestPrivateTargetsDialAndRebinding 验证请求和拨号均执行白名单，DNS 改到未授权地址时不会建连。
func TestPrivateTargetsDialAndRebinding(t *testing.T) {
	for _, rebind := range []bool{false, true} {
		policy, err := parsePrivateTargets(map[string][]string{"www.qdedu.net": {"172.16.21.80/32"}})
		require.NoError(t, err)
		var calls atomic.Int32
		resolver := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			ip := "172.16.21.80"
			if calls.Add(1) > 1 && rebind {
				ip = "172.16.21.81"
			}
			return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
		})
		dialed := ""
		client := newPublicClientWithNetwork(time.Second, resolver, dialerFunc(func(_ context.Context, _ string, address string) (net.Conn, error) {
			dialed = address
			return nil, errors.New("dial sentinel")
		}), policy)
		_, err = client.Get("https://www.qdedu.net/oauth/token")
		require.Error(t, err)
		if rebind {
			require.Empty(t, dialed)
		} else {
			require.Equal(t, "172.16.21.80:443", dialed)
		}
	}
}

// TestPrivateTargetsRedirectPolicy 验证私网例外不放宽跨源、端口变化和 HTTPS 降级限制。
func TestPrivateTargetsRedirectPolicy(t *testing.T) {
	policy, err := parsePrivateTargets(map[string][]string{"www.qdedu.net": {"172.16.21.80/32"}, "other.example": {"172.16.21.80/32"}})
	require.NoError(t, err)
	resolver := resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("172.16.21.80")}}, nil
	})
	client := newPublicClientWithNetwork(time.Second, resolver, nil, policy)
	base, _ := url.Parse("https://www.qdedu.net/token")
	for _, target := range []string{"http://www.qdedu.net/token", "https://other.example/token", "https://www.qdedu.net:444/token"} {
		u, _ := url.Parse(target)
		require.Error(t, client.CheckRedirect(&http.Request{URL: u}, []*http.Request{{URL: base}}))
	}
	same, _ := url.Parse("https://www.qdedu.net/next")
	require.NoError(t, client.CheckRedirect(&http.Request{URL: same}, []*http.Request{{URL: base}}))
}

func TestNewPublicDialContextWithPrivateTargets(t *testing.T) {
	_, err := NewPublicDialContextWithPrivateTargets(map[string][]string{"*.bad.test": {"172.16.1.0/24"}})
	require.Error(t, err)

	dialFn, err := NewPublicDialContextWithPrivateTargets(map[string][]string{"supplier.test": {"172.16.21.80/32"}})
	require.NoError(t, err)
	require.NotNil(t, dialFn)

	_, err = dialFn(context.Background(), "tcp", "127.0.0.1:443")
	require.Error(t, err)
	_, err = dialFn(context.Background(), "tcp", "169.254.169.254:443")
	require.Error(t, err)
}
