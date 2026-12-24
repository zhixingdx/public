package caller_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/apicommon/v1"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/api/rpcclient"
	"github.com/zhixingdx/public/pkg/audit"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/middleware/caller"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/server"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

type echoServer struct {
	lastCaller string
	lastActor  string
	lastMeta   string
}

var echoServiceDesc = grpc.ServiceDesc{
	ServiceName: "test.Echo",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{
		MethodName: "Ping",
		Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			in := new(emptypb.Empty)
			if err := dec(in); err != nil {
				return nil, err
			}
			handler := func(callCtx context.Context, _ any) (any, error) {
				s := srv.(*echoServer)
				s.lastCaller, _ = caller.FromContext(callCtx)
				s.lastActor, _ = audit.ResolveActor(callCtx, "fallback")
				s.lastMeta, _ = meta.GetServiceID(callCtx)
				return &apicommon.Bool{Value: true}, nil
			}
			if interceptor == nil {
				return handler(ctx, in)
			}
			return interceptor(ctx, in, &grpc.UnaryServerInfo{Server: srv, FullMethod: "/test.Echo/Ping"}, handler)
		},
	}},
}

func TestPlaintextAndSPIFFEMutualTLSWorkloadIdentity(t *testing.T) {
	t.Parallel()

	// 1. 受信内网明文模式：校验唯一合法 x-md-global-service-id 与白名单
	plainAddr := freeLocalAddr(t)
	plainEcho := &echoServer{}
	plainCfg := &config.ServerItem{Addr: plainAddr}
	plainSrv, err := server.NewGRPCServer(plainCfg, log.NewStdLogger(io.Discard), nil, server.WithGRPCMiddlewares(caller.Server(plainCfg, caller.WithAllowed("base-static", "base-knowledge"))))
	require.NoError(t, err)
	plainSrv.RegisterService(&echoServiceDesc, plainEcho)
	plainCtx, plainCancel := context.WithCancel(context.Background())
	t.Cleanup(plainCancel)
	go func() { _ = plainSrv.Start(plainCtx) }()
	t.Cleanup(func() { _ = plainSrv.Stop(context.Background()) })
	waitTCP(t, plainAddr)

	plainConn, err := rpcclient.ConnectWithConfig(plainAddr, nil, "test-echo")
	require.NoError(t, err)
	t.Cleanup(func() { _ = plainConn.Close() })

	out := new(apicommon.Bool)
	err = plainConn.Invoke(context.Background(), "/test.Echo/Ping", &emptypb.Empty{}, out)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "缺少 x-md-global-service-id 应拒绝")

	deniedCtx := meta.SetClientServiceID(context.Background(), "unlisted-svc")
	err = plainConn.Invoke(deniedCtx, "/test.Echo/Ping", &emptypb.Empty{}, out)
	require.Equal(t, codes.PermissionDenied, status.Code(err), "未在白名单的调用服务应拒绝")

	subScopeCtx := meta.SetClientServiceID(context.Background(), "base-static:public")
	require.NoError(t, plainConn.Invoke(subScopeCtx, "/test.Echo/Ping", &emptypb.Empty{}, out))
	require.Equal(t, "base-static:public", plainEcho.lastCaller)
	require.Equal(t, "base-static", plainEcho.lastActor)

	// 2. SPIFFE X.509 mTLS 模式：支持 Istio /ns/<ns>/sa/<svc> 与 /service/<svc>，防止持 A 证书伪造 B 服务头
	caFile, srvCert, srvKey, knowledgeCert, knowledgeKey, staticCert, staticKey := writeSPIFFETestPKI(t)
	mtlsAddr := freeLocalAddr(t)
	mtlsEcho := &echoServer{}
	mtlsCfg := &config.ServerItem{
		Addr: mtlsAddr,
		Mtls: &config.MutualTLS{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caFile},
	}
	mtlsSrv, err := server.NewGRPCServer(mtlsCfg, log.NewStdLogger(io.Discard), nil, server.WithGRPCMiddlewares(caller.Server(mtlsCfg, caller.WithAllowed("base-knowledge", "base-static"))))
	require.NoError(t, err)
	mtlsSrv.RegisterService(&echoServiceDesc, mtlsEcho)
	mtlsCtx, mtlsCancel := context.WithCancel(context.Background())
	t.Cleanup(mtlsCancel)
	go func() { _ = mtlsSrv.Start(mtlsCtx) }()
	t.Cleanup(func() { _ = mtlsSrv.Stop(context.Background()) })
	waitTCP(t, mtlsAddr)

	// 2a. Istio 风格 spiffe://cluster.local/ns/oipivot/sa/base-knowledge，未手写 header 时自动由证书派生并写回 metadata
	ragConn, err := rpcclient.ConnectWithConfig(mtlsAddr, &config.Config{
		GrpcClientTLS: &config.ClientTLS{CertFile: knowledgeCert, KeyFile: knowledgeKey, CaFile: caFile, ServerName: "echo.internal"},
	}, "echo")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ragConn.Close() })
	require.NoError(t, ragConn.Invoke(context.Background(), "/test.Echo/Ping", &emptypb.Empty{}, out))
	require.Equal(t, "base-knowledge", mtlsEcho.lastCaller)
	require.Equal(t, "base-knowledge", mtlsEcho.lastMeta)

	// 2b. 持 base-knowledge 证书谎称自己是 base-static -> 直接拒绝
	spoofCtx := meta.SetClientServiceID(context.Background(), "base-static")
	err = ragConn.Invoke(spoofCtx, "/test.Echo/Ping", &emptypb.Empty{}, out)
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// 2c. 持 base-static 证书传递合法子作用域 base-static:private -> 放行
	staticConn, err := rpcclient.ConnectWithConfig(mtlsAddr, &config.Config{
		Server: &config.Server{Name: "base-static"},
		GrpcClientTLS: &config.ClientTLS{
			CertFile: staticCert, KeyFile: staticKey, CaFile: caFile,
			ServerNames: map[string]string{"echo": "echo.internal"},
		},
	}, "echo")
	require.NoError(t, err)
	t.Cleanup(func() { _ = staticConn.Close() })
	require.NoError(t, staticConn.Invoke(meta.SetClientServiceID(context.Background(), "base-static:private"), "/test.Echo/Ping", &emptypb.Empty{}, out))
	require.Equal(t, "base-static:private", mtlsEcho.lastCaller)
	require.Equal(t, "base-static", mtlsEcho.lastActor)
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func waitTCP(t *testing.T, addr string) {
	t.Helper()
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, 5*time.Second, 30*time.Millisecond)
}

func writeSPIFFETestPKI(t *testing.T) (caFile, srvCert, srvKey, knowledgeCert, knowledgeKey, staticCert, staticKey string) {
	t.Helper()
	dir := t.TempDir()
	caPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "oipivot-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caPriv.PublicKey, caPriv)
	require.NoError(t, err)
	caCert, err := x509.ParseCertificate(caDER)
	require.NoError(t, err)
	caFile = filepath.Join(dir, "ca.pem")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600))

	issue := func(serial int64, dnsName, spiffeURI, prefix string, client bool) (string, string) {
		priv, genErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, genErr)
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: prefix},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
		}
		if client {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		} else {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}
		if dnsName != "" {
			tmpl.DNSNames = []string{dnsName}
		}
		if spiffeURI != "" {
			parsed, parseErr := url.Parse(spiffeURI)
			require.NoError(t, parseErr)
			tmpl.URIs = []*url.URL{parsed}
		}
		der, signErr := x509.CreateCertificate(rand.Reader, tmpl, caCert, &priv.PublicKey, caPriv)
		require.NoError(t, signErr)
		keyDER, keyErr := x509.MarshalECPrivateKey(priv)
		require.NoError(t, keyErr)
		certPath := filepath.Join(dir, prefix+".crt")
		keyPath := filepath.Join(dir, prefix+".key")
		require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
		require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
		return certPath, keyPath
	}

	srvCert, srvKey = issue(2, "echo.internal", "", "server", false)
	knowledgeCert, knowledgeKey = issue(3, "", "spiffe://cluster.local/ns/oipivot/sa/base-knowledge", "knowledge", true)
	staticCert, staticKey = issue(4, "", "spiffe://oipivot.internal/service/base-static", "static", true)
	return
}
