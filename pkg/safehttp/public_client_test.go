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

// resolverFunc 把函数适配为测试 DNS 解析器。
type resolverFunc func(context.Context, string) ([]net.IPAddr, error)

// LookupIPAddr 返回测试指定的 DNS 解析结果。
func (f resolverFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

// dialerFunc 把函数适配为测试拨号器。
type dialerFunc func(context.Context, string, string) (net.Conn, error)

// DialContext 记录或执行测试拨号。
func (f dialerFunc) DialContext(ctx context.Context, network string, address string) (net.Conn, error) {
	return f(ctx, network, address)
}

// TestValidatePublicURLRejectsRestrictedTargets 覆盖直接 IP、私网 DNS、特殊用途网段和 URL 凭据。
func TestValidatePublicURLRejectsRestrictedTargets(t *testing.T) {
	t.Parallel()
	privateResolver := resolverFunc(func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.8")}}, nil
	})
	tests := []struct {
		name     string
		rawURL   string
		resolver ipResolver
	}{
		{name: "loopback", rawURL: "http://127.0.0.1/admin", resolver: net.DefaultResolver},
		{name: "metadata", rawURL: "http://169.254.169.254/latest/meta-data", resolver: net.DefaultResolver},
		{name: "private DNS", rawURL: "https://private.example/token", resolver: privateResolver},
		{name: "CGNAT", rawURL: "https://100.64.0.1/token", resolver: net.DefaultResolver},
		{name: "userinfo", rawURL: "https://user:secret@example.com/token", resolver: net.DefaultResolver},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			parsed, err := url.Parse(tt.rawURL)
			require.NoError(t, err)
			require.Error(t, validatePublicURL(context.Background(), parsed, tt.resolver))
		})
	}
}

// TestDialPublicAddressPinsValidatedIP 验证最终拨号使用已校验 IP，而不是把域名交给下层再次解析。
func TestDialPublicAddressPinsValidatedIP(t *testing.T) {
	t.Parallel()
	resolver := resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		require.Equal(t, "oauth.example", host)
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	})
	var dialed string
	dialer := dialerFunc(func(_ context.Context, _ string, address string) (net.Conn, error) {
		dialed = address
		client, server := net.Pipe()
		t.Cleanup(func() {
			_ = client.Close()
			_ = server.Close()
		})
		return client, nil
	})
	connection, err := dialPublicAddress(context.Background(), "tcp", "oauth.example:443", resolver, dialer)
	require.NoError(t, err)
	require.NotNil(t, connection)
	require.Equal(t, "93.184.216.34:443", dialed)
}

// TestPublicClientRejectsDNSRebinding 验证初始校验后若拨号阶段解析为内网，真实拨号不会发生。
func TestPublicClientRejectsDNSRebinding(t *testing.T) {
	t.Parallel()
	var lookups atomic.Int32
	resolver := resolverFunc(func(_ context.Context, _ string) ([]net.IPAddr, error) {
		if lookups.Add(1) == 1 {
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	})
	dialed := false
	dialer := dialerFunc(func(_ context.Context, _ string, _ string) (net.Conn, error) {
		dialed = true
		return nil, errors.New("不应拨号")
	})
	client := newPublicClientWithNetwork(time.Second, resolver, dialer)
	request, err := http.NewRequest(http.MethodGet, "http://rebind.example/token", nil)
	require.NoError(t, err)
	_, err = client.Do(request)
	require.ErrorContains(t, err, "不允许")
	require.False(t, dialed)
}

// TestPublicClientRedirectPolicy 验证跨源、HTTPS 降级和私网重定向都被拒绝。
func TestPublicClientRedirectPolicy(t *testing.T) {
	t.Parallel()
	resolver := resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host == "private.example" {
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	})
	client := newPublicClientWithNetwork(time.Second, resolver, dialerFunc(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("未使用")
	}))
	base, err := url.Parse("https://oauth.example/token")
	require.NoError(t, err)
	tests := []string{
		"https://other.example/token",
		"http://oauth.example/token",
		"https://private.example/token",
	}
	for _, rawTarget := range tests {
		target, parseErr := url.Parse(rawTarget)
		require.NoError(t, parseErr)
		err = client.CheckRedirect(&http.Request{URL: target}, []*http.Request{{URL: base}})
		require.Error(t, err)
	}
}

// TestPublicClientRejectsPrivateSameOriginRedirect 验证同源跳转仍会重新解析 DNS，不能借同一域名跳到私网。
func TestPublicClientRejectsPrivateSameOriginRedirect(t *testing.T) {
	t.Parallel()
	resolver := resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
		require.Equal(t, "oauth.example", host)
		return []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}, nil
	})
	client := newPublicClientWithNetwork(time.Second, resolver, dialerFunc(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("未使用")
	}))
	base, err := url.Parse("https://oauth.example/token")
	require.NoError(t, err)
	target, err := url.Parse("https://oauth.example/redirected-token")
	require.NoError(t, err)
	err = client.CheckRedirect(&http.Request{URL: target}, []*http.Request{{URL: base}})
	require.ErrorContains(t, err, "不允许")
}

func TestPublicClientTimeouts(t *testing.T) {
	t.Parallel()
	for _, targets := range []map[string][]string{nil, {"model.example": {"10.20.0.0/16"}}} {
		client, err := NewPublicClientWithHeaderTimeout(10*time.Minute, 10*time.Minute, targets)
		require.NoError(t, err)
		base := client.Transport.(*validatingTransport).base
		require.Equal(t, 10*time.Minute, client.Timeout)
		require.Equal(t, 10*time.Minute, base.ResponseHeaderTimeout)
		require.Equal(t, publicHTTPTLSHandshakeTimeout, base.TLSHandshakeTimeout)
		require.Nil(t, base.Proxy)
	}
	ordinary := NewPublicClient(10 * time.Minute)
	require.Equal(t, 15*time.Second, ordinary.Transport.(*validatingTransport).base.ResponseHeaderTimeout)
}
