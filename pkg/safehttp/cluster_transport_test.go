package safehttp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

type stubResolver map[string][]net.IPAddr

func (s stubResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	records, ok := s[host]
	if !ok {
		return nil, errors.New("nxdomain")
	}
	return records, nil
}

type recordingDialer struct {
	dialed []string
}

func (d *recordingDialer) DialContext(_ context.Context, _, addr string) (net.Conn, error) {
	d.dialed = append(d.dialed, addr)
	c1, c2 := net.Pipe()
	_ = c2.Close()
	return c1, nil
}

func TestClusterTransportBlocksAllCloudMetadataAndPinsResolvedIP(t *testing.T) {
	dialer := &recordingDialer{}
	cfg := transportConfig{
		resolver: stubResolver{
			"minio.internal":           {{IP: net.ParseIP("10.24.0.8")}},
			"rebind-imds.example.com":  {{IP: net.ParseIP("169.254.169.254")}},
			"rebind-ec2v6.example.com": {{IP: net.ParseIP("fd00:ec2::254")}},
			"rebind-ali.example.com":   {{IP: net.ParseIP("100.100.100.200")}},
		},
		dialer: dialer,
		trustedHostCheck: func(host string) bool {
			return host == "rebind-imds.example.com"
		},
	}
	dialFn := newGuardedDialContext(cfg)

	// 1. 集群内网服务名允许连接，且拨号地址已固定为解析出的 IP（防二次 DNS 重绑定）。
	conn, err := dialFn(context.Background(), "tcp", "minio.internal:9000")
	require.NoError(t, err)
	_ = conn.Close()
	require.Equal(t, []string{"10.24.0.8:9000"}, dialer.dialed)

	// 2. 即使域名在 trustedHostCheck 白名单内，重绑定到云元数据 IMDS 仍被无条件阻断。
	for _, blockedAddr := range []string{
		"169.254.169.254:80",
		"[fd00:ec2::254]:80",
		"[fd00:ec2::1]:80",
		"100.100.100.200:80",
		"0.0.0.0:80",
		"metadata.google.internal:80",
		"sub.metadata.google.internal:80",
		"rebind-imds.example.com:80",
		"rebind-ec2v6.example.com:80",
		"rebind-ali.example.com:80",
	} {
		_, err := dialFn(context.Background(), "tcp", blockedAddr)
		require.ErrorIs(t, err, ErrBlockedAddress, blockedAddr)
	}

	// 3. ValidateEndpointURL 拦截非法 URL 与云元数据字面量。
	require.NoError(t, ValidateEndpointURL("https://api.openai.com/v1"))
	require.Error(t, ValidateEndpointURL("http://user:pass@example.com"))
	require.ErrorIs(t, ValidateEndpointURL("http://169.254.169.254/latest/meta-data"), ErrBlockedAddress)
	require.True(t, IsBlockedMetadataOrSpecialIP(netip.MustParseAddr("fd00:ec2::1234")))
}
