// Package otlp 为日志、指标、追踪统一解析 OTLP gRPC 连接参数。
package otlp

import (
	"encoding/base64"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

const ShutdownTimeout = 5 * time.Second

type Auth struct{ Token, Username, Password string }

type Transport struct {
	Endpoint    string
	Headers     map[string]string
	credentials credentials.TransportCredentials
}

func (t Transport) DialOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithTransportCredentials(t.credentials),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Minute, Timeout: 20 * time.Second}),
	}
}

// Parse 只接受 gRPC 的 host:port，避免 URL、环境变量和配置中的安全选项互相覆盖。
func Parse(endpoint string, plaintext bool, headers map[string]string, auth Auth) (Transport, error) {
	endpoint = strings.TrimSpace(endpoint)
	host, port, err := net.SplitHostPort(endpoint)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || strings.ContainsAny(host, "/\\@?# \t\r\n") || portErr != nil || n == 0 {
		return Transport{}, errors.New("OTLP gRPC endpoint 须为 host:port")
	}
	t := Transport{Endpoint: endpoint, Headers: make(map[string]string, len(headers)+1)}
	if plaintext {
		t.credentials = insecure.NewCredentials()
	} else {
		t.credentials = credentials.NewTLS(nil)
	}
	for k, v := range headers {
		key := strings.ToLower(k)
		if _, exists := t.Headers[key]; exists {
			return Transport{}, errors.New("OTLP headers 含大小写重复的键")
		}
		t.Headers[key] = v
	}
	// 应用配置优先于手写 authorization，其余头逐一保留。认证信息不进入资源属性。
	switch {
	case auth.Token != "":
		t.Headers["authorization"] = "Bearer " + auth.Token
	case auth.Username != "" && auth.Password != "":
		t.Headers["authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(auth.Username+":"+auth.Password))
	}
	return t, nil
}
