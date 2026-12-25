package objectstore

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kratosmetadata "github.com/go-kratos/kratos/v3/metadata"
	"github.com/stretchr/testify/require"
	static "github.com/zhixingdx/public/api/base/static/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const (
	boundedRaw    = "https://objects.example/bucket/tenants/east/private/module/knowledge/202612/base-knowledge/knowledge/lib/index/"
	boundedSecret = "sensitive-signature"
)

type boundedSigner struct {
	static.UnimplementedBaseStaticPortalPlusServer
	origin   string
	requests atomic.Int64
}

func (s *boundedSigner) GetPrivateFileAccess(ctx context.Context, req *static.GetPrivateFileAccessRequest) (*static.GetPrivateFileAccessReply, error) {
	s.requests.Add(1)
	md, _ := metadata.FromIncomingContext(ctx)
	if !req.InternalDownload || req.Service != "base-knowledge" || len(req.KeysOrURLs) != 1 || req.GetExpires() != 30 ||
		strings.Join(md.Get(meta.TenantIDHeader), ",") != "east" || strings.Join(md.Get(meta.ServiceIDHeader), ",") != req.Service ||
		len(md.Get("authorization")) != 0 || len(md.Get("x-md-global-fixture")) != 0 {
		return nil, errors.New("签名主体或范围错误")
	}
	raw := req.KeysOrURLs[0]
	signed := s.origin + strings.TrimPrefix(raw, "https://objects.example") + "?X-Amz-Signature=" + boundedSecret
	switch strings.TrimPrefix(raw, boundedRaw) {
	case "other-host":
		signed = strings.Replace(signed, s.origin, "https://invalid.example", 1)
	case "other-key":
		signed = strings.Replace(signed, "/index/", "/original/", 1)
	case "other-tenant":
		signed = strings.Replace(signed, "/east/", "/west/", 1)
	case "unsigned":
		signed, _, _ = strings.Cut(signed, "?")
	case "invalid":
		signed = "%" + boundedSecret
	case "sign-failed":
		return nil, errors.New(boundedSecret)
	}
	return &static.GetPrivateFileAccessReply{
		Urls: map[string]string{raw: signed}, Status: "allSuccess", Total: 1, Succeeded: 1,
	}, nil
}

type boundedFixture struct {
	store  *StaticStore
	limits DownloadLimits
	signer *boundedSigner
	gets   atomic.Int64
	ctx    context.Context
}

// 真实 gRPC 签名协议与 HTTP 传输，分别计数。签名服务和对象数据使用本地替身。
func newBoundedFixture(t *testing.T, handler http.HandlerFunc) *boundedFixture {
	t.Helper()
	f := &boundedFixture{ctx: meta.ForceInjectTenantID(t.Context(), "east")}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.gets.Add(1)
		if r.ProtoMajor != 1 || !r.Close || r.Method != http.MethodGet || r.URL.Query().Get("X-Amz-Signature") != boundedSecret ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Accept-Encoding") != "" {
			t.Errorf("GET 请求不符合传输约束")
		}
		handler(w, r)
	}))
	t.Cleanup(target.Close)
	f.signer = &boundedSigner{origin: target.URL}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	static.RegisterBaseStaticPortalPlusServer(srv, f.signer)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	client, closeStore, err := NewStaticStoreWithConfig(&StaticConfig{Endpoint: ln.Addr().String(), Service: "base-knowledge"}, nil)
	require.NoError(t, err)
	t.Cleanup(closeStore)
	f.store = client
	f.limits = DownloadLimits{TenantID: "east", Service: "base-knowledge", Dir: "knowledge/lib/index", Origin: target.URL,
		MaxObjects: 2, MaxInflight: 2, MaxBytes: 6}
	return f
}

func (f *boundedFixture) budget(t *testing.T) *DownloadBudget {
	t.Helper()
	b, err := NewDownloadBudget(f.limits)
	require.NoError(t, err)
	return b
}

func TestBoundedDownloadAdmission(t *testing.T) {
	f := newBoundedFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("未授权 GET") })
	for _, origin := range []string{"", "//host", "https://user@host", "https://host/path", "https://host?key=value", "http://host#fragment"} {
		l := f.limits
		l.Origin = origin
		_, err := NewDownloadBudget(l)
		require.ErrorIs(t, err, errDownloadScope)
	}
	for _, dir := range []string{"", "knowledge/../index", "knowledge/_upload/index", "/absolute", "x%2Fy"} {
		l := f.limits
		l.Dir = dir
		_, err := NewDownloadBudget(l)
		require.ErrorIs(t, err, errDownloadScope)
	}
	for _, ctx := range []context.Context{t.Context(), meta.ForceInjectTenantID(f.ctx, "west"), WithManageTenant(f.ctx, "east")} {
		_, err := f.store.DownloadBounded(ctx, boundedRaw+"doc.json", f.budget(t))
		require.ErrorIs(t, err, errDownloadScope)
	}
	b := f.budget(t)
	for _, raw := range []string{
		"", boundedRaw + "doc.json?sign=bad", boundedRaw + "doc%2Ffile", boundedRaw + "../old", boundedRaw + "extra/doc",
		strings.Replace(boundedRaw, "/east/", "/west/", 1) + "obj",
		strings.Replace(boundedRaw, "/private/", "/public/", 1) + "obj",
		strings.Replace(boundedRaw, "/private/module/knowledge/202612/", "/", 1) + "obj",
		strings.Replace(boundedRaw, "/base-knowledge/", "/base-static/", 1) + "obj",
		strings.Replace(boundedRaw, "/lib/", "/lib2/", 1) + "obj",
		strings.Replace(boundedRaw, "/tenants/", "/_upload/", 1) + "obj",
		strings.Replace(boundedRaw, "202612", "202613", 1) + "obj",
	} {
		_, err := f.store.DownloadBounded(f.ctx, raw, b)
		require.ErrorIs(t, err, errDownloadScope)
	}
	require.Zero(t, f.signer.requests.Load())
	for _, name := range []string{"other-host", "other-key", "other-tenant", "invalid", "unsigned", "sign-failed"} {
		b = f.budget(t)
		got, err := f.store.DownloadBounded(f.ctx, boundedRaw+name, b)
		require.Nil(t, got)
		require.Error(t, err)
		require.NotContains(t, err.Error(), boundedSecret)
		require.Equal(t, DownloadUsage{Signatures: 1, Failures: 1}, b.Usage())
	}
	require.EqualValues(t, 6, f.signer.requests.Load())
	require.Zero(t, f.gets.Load())
}

func TestBoundedDownloadRevocation(t *testing.T) {
	f := newBoundedFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("撤权后不得读取") })
	revoked := errors.New("员工已停用")
	var calls int
	f.limits.BeforeRequest = func(ctx context.Context) error {
		calls++
		if calls == 2 {
			return revoked
		}
		return nil
	}
	b := f.budget(t)
	_, err := f.store.DownloadBounded(f.ctx, boundedRaw+"doc", b)
	require.ErrorIs(t, err, revoked)
	require.EqualValues(t, 1, f.signer.requests.Load())
	require.Zero(t, f.gets.Load())
	require.Equal(t, DownloadUsage{Signatures: 1, Failures: 1}, b.Usage())
}

func TestBoundedDownloadDeadlineAndIdentity(t *testing.T) {
	f := newBoundedFixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	expired, cancel := context.WithDeadline(f.ctx, time.Now().Add(-time.Second))
	defer cancel()
	_, err := f.store.DownloadBounded(expired, boundedRaw+"doc", f.budget(t))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Zero(t, f.signer.requests.Load())
	f.limits.MaxObjects = 1
	b := f.budget(t)
	ctx := kratosmetadata.NewServerContext(f.ctx, kratosmetadata.Metadata{
		meta.TenantIDHeader: {"east"}, meta.ServiceIDHeader: {"shared-ai"}, "x-md-global-fixture": {boundedSecret},
	})
	ctx = kratosmetadata.NewClientContext(ctx, kratosmetadata.Metadata{meta.ServiceIDHeader: {"shared-ai"}})
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", boundedSecret)
	got, err := f.store.DownloadBounded(ctx, boundedRaw+"doc", b)
	require.NoError(t, err)
	require.Equal(t, "ok", string(got))
	_, err = f.store.DownloadBounded(ctx, boundedRaw+"other", b)
	require.ErrorIs(t, err, ErrDownloadLimit)
	require.EqualValues(t, 1, f.signer.requests.Load())
	require.EqualValues(t, 1, f.gets.Load())
	require.Equal(t, DownloadUsage{Signatures: 1, Gets: 1, Bytes: 2}, b.Usage())
}

func TestBoundedDownloadResponse(t *testing.T) {
	f := newBoundedFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/redirect"):
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		case strings.HasSuffix(r.URL.Path, "/compressed"):
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, "data")
		case strings.HasSuffix(r.URL.Path, "/error"):
			http.Error(w, boundedSecret, http.StatusServiceUnavailable)
		case strings.HasSuffix(r.URL.Path, "/partial"):
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "data")
		case strings.HasSuffix(r.URL.Path, "/unknown"):
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "data")
		case strings.HasSuffix(r.URL.Path, "/short"):
			w.Header().Set("Content-Length", "5")
			_, _ = io.WriteString(w, "abc")
		case strings.HasSuffix(r.URL.Path, "/overflow"):
			w.Header().Set("Content-Length", "1073741824")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/disconnect"):
			panic(http.ErrAbortHandler)
		default:
			_, _ = io.WriteString(w, "abc")
		}
	})
	for _, name := range []string{"redirect", "compressed", "error", "partial", "unknown", "short", "overflow", "disconnect"} {
		t.Run(name, func(t *testing.T) {
			before := f.gets.Load()
			b := f.budget(t)
			ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
			defer cancel()
			got, err := f.store.DownloadBounded(ctx, boundedRaw+name, b)
			require.Error(t, err)
			require.Nil(t, got)
			require.NotContains(t, err.Error(), boundedSecret)
			want := DownloadUsage{Signatures: 1, Gets: 1, Failures: 1}
			if name == "overflow" {
				require.ErrorIs(t, err, ErrDownloadLimit)
			}
			if name == "short" {
				want.Bytes = 3
			}
			require.Equal(t, want, b.Usage())
			require.Equal(t, before+1, f.gets.Load())
		})
	}
	b := f.budget(t)
	for _, name := range []string{"a", "b"} {
		got, err := f.store.DownloadBounded(f.ctx, boundedRaw+name, b)
		require.NoError(t, err)
		require.Equal(t, []byte("abc"), got)
	}
	_, err := f.store.DownloadBounded(f.ctx, boundedRaw+"c", b)
	require.ErrorIs(t, err, ErrDownloadLimit)
	require.Equal(t, DownloadUsage{Signatures: 2, Gets: 2, Bytes: 6}, b.Usage())
	require.EqualValues(t, 10, f.signer.requests.Load())
	require.EqualValues(t, 10, f.gets.Load())
}

func TestBoundedDownloadSharedBudget(t *testing.T) {
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	f := newBoundedFixture(t, func(w http.ResponseWriter, r *http.Request) {
		ready <- struct{}{}
		select {
		case <-release:
			_, _ = io.WriteString(w, "four")
		case <-r.Context().Done():
		}
	})
	f.limits.MaxObjects = 3
	b := f.budget(t)
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	done := make(chan error, 2)
	for _, name := range []string{"one", "two"} {
		go func() {
			_, err := f.store.DownloadBounded(ctx, boundedRaw+name, b)
			done <- err
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("并发读取未开始")
		}
	}
	_, err := f.store.DownloadBounded(ctx, boundedRaw+"two", b)
	require.ErrorIs(t, err, errDownloadScope)
	_, err = f.store.DownloadBounded(ctx, boundedRaw+"three", b)
	require.ErrorIs(t, err, ErrDownloadLimit)
	close(release)
	a, z := <-done, <-done
	require.True(t, (a == nil && errors.Is(z, ErrDownloadLimit)) || (z == nil && errors.Is(a, ErrDownloadLimit)))
	require.Equal(t, DownloadUsage{Signatures: 2, Gets: 2, Failures: 1, Bytes: 4}, b.Usage())
	require.EqualValues(t, 2, f.signer.requests.Load())
	require.EqualValues(t, 2, f.gets.Load())
}

func TestBoundedDownloadCancel(t *testing.T) {
	reading := make(chan struct{})
	f := newBoundedFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "6")
		w.(http.Flusher).Flush()
		close(reading)
		<-r.Context().Done()
	})
	b := f.budget(t)
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.store.DownloadBounded(ctx, boundedRaw+"doc", b)
		done <- err
	}()
	select {
	case <-reading:
		cancel()
	case <-ctx.Done():
		t.Fatal("读取未开始")
	}
	require.ErrorIs(t, <-done, context.Canceled)
	require.Equal(t, DownloadUsage{Signatures: 1, Gets: 1, Failures: 1}, b.Usage())
}
