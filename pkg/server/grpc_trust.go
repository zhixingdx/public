package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"slices"
	"strings"

	googlegrpc "google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

type methodTrust struct {
	file    string
	methods []string
}

// WithGRPCMethodTrust 为一组已注册方法指定独立的客户端签发根。
// 握手时允许各信任域建立连接，每次调用仍要同时通过签发根、工作负载和方法准入校验。
func WithGRPCMethodTrust(clientCAFile string, methods ...string) GRPCOption {
	return func(o *grpcBuildOptions) {
		o.trust = append(o.trust, methodTrust{strings.TrimSpace(clientCAFile), slices.Clone(methods)})
	}
}

type trustDomains struct {
	roots   map[string]int
	methods map[string]int
}

func (d *trustDomains) load(c *tls.Config, file string, domain int) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	n := 0
	for raw = bytes.TrimSpace(raw); len(raw) != 0; raw = bytes.TrimSpace(raw) {
		start := raw
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || !bytes.HasPrefix(start, []byte("-----BEGIN CERTIFICATE-----")) || bytes.Count(start[:len(start)-len(raw)], []byte("-----BEGIN ")) != 1 {
			return fmt.Errorf("工作负载信任根文件需仅含 PEM 证书")
		}
		ca, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !ca.IsCA || !ca.BasicConstraintsValid {
			return fmt.Errorf("无效的工作负载 CA 证书")
		}
		key := string(ca.RawSubjectPublicKeyInfo)
		if prev, ok := d.roots[key]; ok && prev != domain {
			return fmt.Errorf("工作负载信任域不能共用同一签发公钥")
		}
		d.roots[key] = domain
		c.ClientCAs.AddCert(ca)
		n++
	}
	if n == 0 {
		return fmt.Errorf("工作负载签发根不能为空")
	}
	return nil
}

func prepareTrustDomains(c *tls.Config, base string, groups []methodTrust) (*trustDomains, error) {
	if len(groups) == 0 {
		return nil, nil
	}
	if c == nil || base == "" {
		return nil, fmt.Errorf("方法信任域必须配置双向认证和默认客户端 CA")
	}
	// 用同一份内容构建 TLS 根池和方法映射，配置轮转不能导致验证使用不同快照。
	c.ClientCAs = x509.NewCertPool()
	d := &trustDomains{roots: map[string]int{}, methods: map[string]int{}}
	if err := d.load(c, base, 0); err != nil {
		return nil, err
	}
	for i, g := range groups {
		if g.file == "" || len(g.methods) == 0 {
			return nil, fmt.Errorf("独立签发根和方法集合不能为空")
		}
		if err := d.load(c, g.file, i+1); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *trustDomains) bind(groups []methodTrust, info map[string]googlegrpc.ServiceInfo) error {
	if d == nil {
		return nil
	}
	m := grpcMethods{rules: map[string]callerSet{}, aliases: map[string]string{}}
	for svc, desc := range info {
		for _, method := range desc.Methods {
			m.add(svc, method.Name, nil)
			path := "/" + svc + "/" + method.Name
			m.aliases[path] = path
		}
	}
	seen := map[string]string{}
	for i, g := range groups {
		for _, name := range g.methods {
			path, err := m.resolve(name, seen)
			if err != nil {
				return err
			}
			d.methods[path] = i + 1
		}
	}
	return nil
}

// 只接受 TLS 已验证链的锚点。多条路径中有任一条不属于指定信任域都拒绝。
func (d *trustDomains) allows(ctx context.Context, method string) bool {
	if d == nil {
		return true
	}
	p, ok := peer.FromContext(ctx)
	if !ok || p == nil {
		return false
	}
	certs, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(certs.State.VerifiedChains) == 0 {
		return false
	}
	for _, chain := range certs.State.VerifiedChains {
		if len(chain) < 2 || chain[len(chain)-1] == nil {
			return false
		}
		domain, ok := d.roots[string(chain[len(chain)-1].RawSubjectPublicKeyInfo)]
		if !ok || d.methods[method] != domain {
			return false
		}
	}
	return true
}
