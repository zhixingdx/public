package rpcclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"slices"

	"google.golang.org/grpc/credentials"
)

// 仅配置客户端证书不能保证服务端请求了证书。每次握手单独记录是否完成证书选择，
// 仍由 gRPC 的 TLS 实现负责验证服务端、协商 HTTP/2 及处理取消。
type mutualCredentials struct {
	credentials.TransportCredentials
	config *tls.Config
}

// requiredMTLS 对文件和自定义凭据执行同一套客户端校验，不修改调用方的 TLS 配置。
func requiredMTLS(cfg *tls.Config) (credentials.TransportCredentials, error) {
	if cfg == nil || cfg.InsecureSkipVerify {
		return nil, errors.New("内部 gRPC 必须使用双向 TLS 并校验服务端证书")
	}
	if cfg.GetClientCertificate == nil && !slices.ContainsFunc(cfg.Certificates, hasClientKey) {
		return nil, errors.New("内部 gRPC 双向 TLS 缺少客户端证书或私钥")
	}
	cfg = cfg.Clone()
	cfg.MinVersion = max(cfg.MinVersion, tls.VersionTLS13)
	// 恢复旧会话时服务端可能不再请求证书。此模式要求新连接重新验证工作负载身份。
	cfg.ClientSessionCache = nil
	return &mutualCredentials{credentials.NewTLS(cfg), cfg}, nil
}

func hasClientKey(cert tls.Certificate) bool {
	return len(cert.Certificate) > 0 && len(cert.Certificate[0]) > 0 && cert.PrivateKey != nil
}

func (c *mutualCredentials) Clone() credentials.TransportCredentials {
	return &mutualCredentials{c.TransportCredentials.Clone(), c.config}
}

func (c *mutualCredentials) ClientHandshake(ctx context.Context, authority string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	cfg := c.config.Clone()
	sent := false
	cfg.GetClientCertificate = func(req *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		if selectCert := c.config.GetClientCertificate; selectCert != nil {
			cert, err := selectCert(req)
			if err != nil {
				return nil, err
			}
			if cert != nil && hasClientKey(*cert) {
				sent = true
				return cert, nil
			}
		} else {
			for i := range cfg.Certificates {
				cert := &cfg.Certificates[i]
				if hasClientKey(*cert) && req.SupportsCertificate(cert) == nil {
					sent = true
					return cert, nil
				}
			}
		}
		return nil, errors.New("内部 gRPC 双向 TLS 缺少匹配的客户端证书")
	}
	conn, info, err := credentials.NewTLS(cfg).ClientHandshake(ctx, authority, raw)
	if err == nil && !sent {
		_ = conn.Close()
		return nil, nil, errors.New("内部 gRPC 服务端未请求客户端证书")
	}
	return conn, info, err
}
