package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// APISIX 全局规则没有 labels。用本命名空间的 ConfigMap 记录已认领的固定 ID。
// 只发布普通业务路由时完全不访问 Kubernetes API。
type ownership struct {
	client              *http.Client
	url, token, version string
	keys                map[string]string
}

func openOwnership(ctx context.Context, namespace string) (*ownership, error) {
	const dir = "/var/run/secrets/kubernetes.io/serviceaccount/"
	token, e := os.ReadFile(dir + "token")
	if e != nil {
		return nil, fmt.Errorf("管理全局插件需要规则 Job 的 ServiceAccount: %w", e)
	}
	ca, e := os.ReadFile(dir + "ca.crt")
	if e != nil {
		return nil, e
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("Kubernetes CA 无效")
	}
	endpoint := "https://" + net.JoinHostPort(os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")) + "/api/v1/namespaces/" + namespace + "/configmaps/gateway-rule-owners"
	l := &ownership{client: &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}, url: endpoint, token: string(token)}
	return l, l.update(ctx, "GET", nil)
}
func (l *ownership) owns(id string) bool { return l.keys[id] == "owned" }
func (l *ownership) update(ctx context.Context, method string, b []byte) error {
	req, e := http.NewRequestWithContext(ctx, method, l.url, bytes.NewReader(b))
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+l.token)
	req.Header.Set("Content-Type", "application/merge-patch+json")
	r, e := l.client.Do(req)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode/100 != 2 {
		return fmt.Errorf("规则归属 ConfigMap %s 返回 %d", method, r.StatusCode)
	}
	var v struct {
		Metadata struct{ ResourceVersion string }
		Data     map[string]string
	}
	if e = json.NewDecoder(r.Body).Decode(&v); e != nil {
		return e
	}
	l.version, l.keys = v.Metadata.ResourceVersion, v.Data
	return nil
}
func (l *ownership) set(ctx context.Context, id string, on bool) error {
	if l.owns(id) == on {
		return nil
	}
	var v any
	if on {
		v = "owned"
	}
	b, e := json.Marshal(object{"metadata": object{"resourceVersion": l.version}, "data": object{id: v}})
	if e != nil {
		return e
	}
	return l.update(ctx, "PATCH", b)
}
