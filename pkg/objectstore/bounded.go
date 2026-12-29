package objectstore

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	kratosmetadata "github.com/go-kratos/kratos/v3/metadata"
	static "github.com/zhixingdx/public/api/base/static/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/s3url"
	"google.golang.org/grpc/metadata"
)

// BoundedDownloader 仅供受控批次读取正式私有对象。不支持此接口时不能回退到 Download。
type BoundedDownloader interface {
	DownloadBounded(ctx context.Context, rawURL string, budget *DownloadBudget) ([]byte, error)
}

// DownloadLimits 由服务端冻结。Origin 是具体签名目的地的协议、主机和端口。
// Dir 对应服务上传时的相对目录。BeforeRequest 在每次签名和 GET 前复核准入，须支持并发。
type DownloadLimits struct {
	TenantID, Service, Dir, Origin string
	MaxObjects, MaxInflight        int
	MaxBytes                       int64
	BeforeRequest                  func(context.Context) error
}

// DownloadUsage 按派发前占用统计签名和 GET，失败不退还。Bytes 为应用读取的正文，包含失败残片。
type DownloadUsage struct {
	Signatures, Gets, Failures, Bytes int64
}

// DownloadBudget 每批独立创建，所有分路共用。调用方负责在任一读取失败时取消同批上下文。
type DownloadBudget struct {
	limits   DownloadLimits
	mu       sync.Mutex
	started  map[string]bool
	inflight int
	reserved int64
	usage    DownloadUsage
}

var (
	// ErrDownloadLimit 表示已触及本批次数、并发或读取字节上限。
	ErrDownloadLimit  = errors.New("超出对象读取限额")
	errDownloadScope  = errors.New("未获准读取该对象")
	errDownloadFailed = errors.New("私有对象读取失败")
	downloadSegment   = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.@-]{0,127}$`)
)

// NewDownloadBudget 只允许明确指定的对象源与目录，拒绝无上限或关闭的配置。
func NewDownloadBudget(limits DownloadLimits) (*DownloadBudget, error) {
	u, err := url.Parse(limits.Origin)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		limits.Origin != u.Scheme+"://"+u.Host || !meta.ValidTenantID(limits.TenantID) || !meta.ValidWorkloadName(limits.Service) ||
		strings.Contains(limits.TenantID+limits.Service, "/") ||
		limits.MaxObjects < 1 || limits.MaxInflight < 1 || limits.MaxBytes < 1 {
		return nil, errDownloadScope
	}
	for part := range strings.SplitSeq(limits.TenantID+"/"+limits.Service+"/"+limits.Dir, "/") {
		if !downloadSegment.MatchString(part) || part == TemporaryUploadMarker {
			return nil, errDownloadScope
		}
	}
	return &DownloadBudget{limits: limits, started: make(map[string]bool)}, nil
}

// Usage 提供同一时刻的批次读量，不暴露对象标识或签名。
func (b *DownloadBudget) Usage() DownloadUsage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usage
}

// 仅支持正式租户分区，未按租户分区的独享桶不在本入口放行。桶、源站及租户根由 base-static 再核实。
func (b *DownloadBudget) objectPath(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		raw != u.Scheme+"://"+u.Host+u.Path || path.Clean(u.Path) != u.Path || strings.ContainsAny(u.Path, "\\%") ||
		strings.Contains(u.Path, "/"+TemporaryUploadMarker+"/") || !downloadSegment.MatchString(path.Base(u.Path)) {
		return "", errDownloadScope
	}
	l := b.limits
	root, ok := strings.CutSuffix(path.Dir(u.Path), "/"+l.Service+"/"+l.Dir)
	if !ok {
		return "", errDownloadScope
	}
	if !strings.HasSuffix(path.Dir(root), "/"+l.TenantID+"/private/module/"+l.Service) || strings.Count(root, "/private/module/") != 1 {
		return "", errDownloadScope
	}
	if !s3url.MatchPrefix(raw, []string{"static://managed/" + l.Service}) {
		return "", errDownloadScope
	}
	return u.Path, nil
}

// begin 为单个对象登记操作并检查请求预算。
func (b *DownloadBudget) begin(key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started[key] || b.usage.Failures > 0 {
		return errDownloadScope
	}
	if b.inflight >= b.limits.MaxInflight || len(b.started) >= b.limits.MaxObjects || b.reserved >= b.limits.MaxBytes {
		return ErrDownloadLimit
	}
	b.inflight++
	b.started[key] = true
	return nil
}

// before 在请求签名或下载前核对取消状态与剩余额度。
func (b *DownloadBudget) before(ctx context.Context, signature bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if check := b.limits.BeforeRequest; check != nil {
		if err := check(ctx); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.usage.Failures > 0 {
		return errDownloadFailed
	}
	if b.reserved >= b.limits.MaxBytes {
		return ErrDownloadLimit
	}
	if signature {
		b.usage.Signatures++
	} else {
		b.usage.Gets++
	}
	return nil
}

// 不额外发 HEAD。取得响应头后先整体预留，再分配内存并读取正文。短读失败也保留原占用。
func (b *DownloadBudget) reserve(n int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.usage.Failures > 0 {
		return errDownloadFailed
	}
	if n <= 0 || n > b.limits.MaxBytes-b.reserved {
		return ErrDownloadLimit
	}
	b.reserved += n
	return nil
}

// 只发一次 HTTP/1 请求。直接 RoundTrip 禁止重定向，关闭长连接避免复用旧连接时自动重试。
// 不读环境代理，不自动解压。响应失败时不要把地址、签名或服务端正文带入错误。
var boundedTransport = func() *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		Protocols: protocols, DisableKeepAlives: true, DisableCompression: true,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second, MaxResponseHeaderBytes: 16 << 10,
	}
}()

// DownloadBounded 仅请求当前租户服务的内部签名，签名前后对象路径必须一致。
func (s *StaticStore) DownloadBounded(ctx context.Context, rawURL string, b *DownloadBudget) (data []byte, err error) {
	if b == nil || s == nil || s.service == "" || s.service != b.limits.Service {
		return nil, errDownloadScope
	}
	manage, tenant, _ := staticCallScope(ctx, false)
	if manage || tenant != b.limits.TenantID {
		return nil, errDownloadScope
	}
	key, err := b.objectPath(rawURL)
	if err != nil {
		return nil, err
	}
	if err := b.begin(key); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var read int
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.inflight--
		b.usage.Bytes += int64(read)
		if ctx.Err() != nil {
			data, err = nil, ctx.Err()
		}
		if err != nil {
			b.usage.Failures++
		}
	}()
	if err := b.before(ctx, true); err != nil {
		return nil, err
	}
	ttl := int32(30)
	// 保留本次期限、取消与追踪，只传资源租户。签名 RPC 的逐跳调用方由已装配的客户端注入。
	signCtx := metadata.NewOutgoingContext(ctx, metadata.MD{})
	signCtx = kratosmetadata.NewClientContext(signCtx, kratosmetadata.Metadata{})
	signCtx = kratosmetadata.NewServerContext(signCtx, kratosmetadata.Metadata{meta.TenantIDHeader: {tenant}})
	reply, err := s.privateFileAccess(signCtx, &static.GetPrivateFileAccessRequest{
		Service: s.service, Bucket: s.bucket, InternalDownload: true, KeysOrUrls: []string{rawURL}, Expires: &ttl,
	})
	if err != nil || reply.GetStatus() != "allSuccess" || reply.GetTotal() != 1 || reply.GetSucceeded() != 1 ||
		reply.GetFailed() != 0 || len(reply.GetErrors()) != 0 || len(reply.GetUrls()) != 1 {
		return nil, errDownloadFailed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reply.GetUrls()[rawURL], nil)
	if err != nil || req.URL.User != nil || req.URL.Scheme+"://"+req.URL.Host != b.limits.Origin ||
		req.URL.EscapedPath() != key || req.URL.Fragment != "" || req.URL.Query().Get("X-Amz-Signature") == "" {
		return nil, errDownloadScope
	}
	if err := b.before(ctx, false); err != nil {
		return nil, err
	}
	resp, err := boundedTransport.RoundTrip(req)
	if err != nil {
		return nil, errDownloadFailed
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Uncompressed || len(resp.TransferEncoding) > 0 ||
		len(resp.Header.Values("Content-Encoding")) > 0 || len(resp.Header.Values("Content-Range")) > 0 {
		return nil, errDownloadFailed
	}
	if err := b.reserve(resp.ContentLength); err != nil {
		return nil, err
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, resp.ContentLength))
	read = len(data)
	if err != nil || int64(read) != resp.ContentLength {
		return nil, errDownloadFailed
	}
	return data, nil
}
