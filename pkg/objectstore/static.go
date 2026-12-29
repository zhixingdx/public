package objectstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	kratosmetadata "github.com/go-kratos/kratos/v3/metadata"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/samber/lo"
	static "github.com/zhixingdx/public/api/base/static/v1"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/api/rpcclient"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

type manageTenantKey struct{}

// WithManageTenant 标记管理端控制面调用并显式指定存储归属租户，不注入门户 x-md-global-tenantid。
func WithManageTenant(ctx context.Context, tenantID string) context.Context {
	return context.WithValue(ctx, manageTenantKey{}, strings.TrimSpace(tenantID))
}

// withoutTenantMetadata 清除传入的租户元数据，避免污染平台文件请求。
func withoutTenantMetadata(ctx context.Context) context.Context {
	if md, ok := kratosmetadata.FromServerContext(ctx); ok {
		cloned := md.Clone()
		delete(cloned, meta.TenantIDHeader)
		ctx = kratosmetadata.NewServerContext(ctx, cloned)
	}
	if md, ok := kratosmetadata.FromClientContext(ctx); ok {
		cloned := md.Clone()
		delete(cloned, meta.TenantIDHeader)
		ctx = kratosmetadata.NewClientContext(ctx, cloned)
	}
	return ctx
}

// optionalTenantPtr 区分未指定租户和明确目标租户。
func optionalTenantPtr(tenantID string) *string {
	if tenantID == "" {
		return nil
	}
	return &tenantID
}

// staticCallScope 区分门户与管理端对象存储调用：
// 租户调用使用资源上下文，平台调用剥离会话租户并显式传参。
func staticCallScope(ctx context.Context, requireWriteTenant bool) (useManage bool, tenantID string, callCtx context.Context) {
	if explicit, ok := ctx.Value(manageTenantKey{}).(string); ok {
		return true, explicit, withoutTenantMetadata(ctx)
	}
	isManage := auth.RestrictedTenantID(ctx) != ""
	if !isManage {
		if tr, ok := transport.FromServerContext(ctx); ok && auth.IsPlatformOperation(tr.Operation()) {
			isManage = true
		}
	}
	if tid, err := meta.GetTenantID(ctx); err == nil && tid != "" {
		if isManage {
			return true, tid, withoutTenantMetadata(ctx)
		}
		return false, tid, ctx
	}
	if requireWriteTenant {
		return true, auth.RestrictedTenantID(ctx), withoutTenantMetadata(ctx)
	}
	return true, "", withoutTenantMetadata(ctx)
}

// StaticStore 通过 base-static 服务实现的 ObjectStore
// 上传/下载通过预签名 URL + HTTP 直达 S3，gRPC 只交换凭证
type StaticStore struct {
	conn       *grpc.ClientConn
	ownsConn   bool
	client     static.StaticInternalServiceClient
	httpClient *http.Client
	host       string
	service    string
	bucket     string
}

// StaticConfig StaticStore 配置
type StaticConfig struct {
	// base-static gRPC 地址（如 "discovery:///base-static"）
	Endpoint string
	// 调用方服务名（如 "shared-ai"），用于 GetUploadCredential 的 service 参数
	Service string
	// 可选，指定 bucket
	Bucket string
	// CDN host（用于 Host() 返回值和 URL 匹配判断）
	Host string
}

// NewStaticStoreWithConfig 基于全局配置创建连接至 base-static 的对象存储，自动启用 grpcClientTls、注入服务身份并返回连接关闭函数。
func NewStaticStoreWithConfig(cfg *StaticConfig, rootConf *config.Config) (*StaticStore, func(), error) {
	if cfg == nil || strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, nil, fmt.Errorf("StaticStore 配置缺少 staticEndpoint")
	}

	var opts []rpcclient.Option
	if strings.TrimSpace(rootConf.GetServer().GetName()) == "" && strings.TrimSpace(cfg.Service) != "" {
		opts = append(opts, rpcclient.WithCallerService(cfg.Service))
	}
	conn, err := rpcclient.ConnectWithConfig(cfg.Endpoint, rootConf, "base-static", opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("连接 base-static 失败: %w", err)
	}
	store, err := NewStaticStoreWithConn(cfg, conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	store.ownsConn = true
	return store, func() { _ = store.Close() }, nil
}

// NewStaticStoreWithConn 复用调用方托管的 base-static gRPC 连接创建对象存储客户端（连接生命周期由调用方负责释放）。
func NewStaticStoreWithConn(cfg *StaticConfig, conn *grpc.ClientConn) (*StaticStore, error) {
	if cfg == nil {
		return nil, fmt.Errorf("StaticStore 配置不能为空")
	}
	if conn == nil {
		return nil, fmt.Errorf("base-static 连接不能为空")
	}
	host := cfg.Host
	if host != "" && !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
		host = "https://" + host
	}
	host = strings.TrimSuffix(host, "/")

	return &StaticStore{
		conn:       conn,
		ownsConn:   false,
		client:     static.NewStaticInternalServiceClient(conn),
		httpClient: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		host:       host,
		service:    cfg.Service,
		bucket:     cfg.Bucket,
	}, nil
}

// Close 关闭由 StaticStore 独占创建的底层 base-static gRPC 连接。
func (s *StaticStore) Close() error {
	if s == nil || !s.ownsConn || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}

// Upload 通过 base-static 签发的私有凭证上传对象，并返回可持久化的访问引用。
func (s *StaticStore) Upload(ctx context.Context, key string, data []byte, contentType string) (string, error) {
	return s.UploadReader(ctx, key, bytes.NewReader(data), int64(len(data)), contentType)
}

// ConfirmTemporaryUploads 将一批受管 URL 交给 Static 在当前资源或管理归属租户下确认。
func (s *StaticStore) ConfirmTemporaryUploads(ctx context.Context, urls []string) (map[string]string, error) {
	confirmed := make(map[string]string)
	useManage, tenantID, callCtx := staticCallScope(ctx, true)
	for batch := range slices.Chunk(urls, 64) {
		inner := &static.ConfirmTemporaryUploadsRequest{
			Service: s.service, Bucket: s.bucket, Urls: batch, Scope: UploadScopeFromContext(ctx),
		}
		var (
			reply interface{ GetUrls() map[string]string }
			err   error
		)
		if useManage {
			reply, err = s.client.ConfirmPlatformTemporaryUploads(callCtx, &static.ConfirmPlatformTemporaryUploadsRequest{
				TenantId: tenantID,
				Request:  inner,
			})
		} else {
			reply, err = s.client.ConfirmTemporaryUploads(callCtx, inner)
		}
		if err != nil {
			return nil, NormalizeUploadError(err)
		}
		for source, destination := range reply.GetUrls() {
			confirmed[source] = destination
		}
	}
	return confirmed, nil
}

// UploadReader 使用 base-static 签发的私有 URL 直接流式上传已知长度内容。
func (s *StaticStore) UploadReader(ctx context.Context, key string, reader io.Reader, size int64, contentType string) (string, error) {
	dir, filename := splitKeyToDirAndFilename(key)
	scope := &static.UploadScope{ActorType: "service", ActorId: s.service, Purpose: "SERVICE_FILE"}
	reply, err := s.IssueTemporaryUpload(ctx, &static.GetUploadCredentialRequest{Dir: dir, Type: contentType, Filename: filename, Private: lo.ToPtr(true), SizeBytes: size, Scope: scope})
	if err != nil {
		return "", fmt.Errorf("获取上传凭证失败: %w", err)
	}
	if reply.GetUploadUrl() == "" || reply.GetAccessUrl() == "" {
		return "", fmt.Errorf("未收到完整的临时上传凭证")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, reply.UploadUrl, reader)
	if err != nil {
		return "", fmt.Errorf("创建上传请求失败: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	if size >= 0 {
		req.ContentLength = size
	}
	applySignedHeadersFromPresignedURL(req)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("上传到 S3 失败")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("上传到 S3 返回 %d", resp.StatusCode)
	}
	confirmed, err := s.ConfirmTemporaryUploads(WithUploadScope(ctx, scope), []string{reply.AccessUrl})
	if err != nil {
		return "", fmt.Errorf("确认上传失败: %w", err)
	}
	dst := confirmed[reply.AccessUrl]
	if dst == "" || IsTemporaryUploadURL(dst) {
		return "", fmt.Errorf("未收到正式文件地址")
	}
	return buildAccessURL(dst, ""), nil
}

// applySignedHeadersFromPresignedURL 根据预签名 URL 要求补齐必须请求头。
// 当前主要处理 x-amz-acl：若签名中包含该 header，但客户端未显式设置，则按私有对象补默认值，避免签名校验 403。
func applySignedHeadersFromPresignedURL(req *http.Request) {
	if req == nil || req.URL == nil {
		return
	}
	signedHeaders := req.URL.Query().Get("X-Amz-SignedHeaders")
	if signedHeaders == "" {
		signedHeaders = req.URL.Query().Get("x-amz-signedheaders")
	}
	if signedHeaders == "" {
		return
	}
	for _, header := range strings.Split(strings.ToLower(signedHeaders), ";") {
		switch strings.TrimSpace(header) {
		case "x-amz-acl":
			if req.Header.Get("x-amz-acl") == "" {
				req.Header.Set("x-amz-acl", "private")
			}
		}
	}
}

// Download 向文件服务取得读取资格后获取内容。
func (s *StaticStore) Download(ctx context.Context, rawURL string) ([]byte, error) {
	reply, err := s.privateFileAccess(ctx, &static.GetPrivateFileAccessRequest{
		Bucket: s.bucket, InternalDownload: true,
		Service:    s.service,
		KeysOrUrls: []string{rawURL},
	})
	if err != nil {
		return nil, fmt.Errorf("获取下载凭证失败: %w", err)
	}

	presignedURL, ok := reply.GetUrls()[rawURL]
	if !ok || presignedURL == "" {
		return nil, fmt.Errorf("未获取到预签名 URL: %s", rawURL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, presignedURL, nil)
	if err != nil {
		return nil, fmt.Errorf("创建下载请求失败: %w", err)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("从 S3 下载失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("从 S3 下载返回 %d: %s", resp.StatusCode, string(body))
	}

	return io.ReadAll(resp.Body)
}

// Delete 按平台或租户范围提交对象删除请求。
func (s *StaticStore) Delete(ctx context.Context, rawURL string) error {
	useManage, tenantID, callCtx := staticCallScope(ctx, false)
	inner := &static.DeleteObjectsRequest{
		Bucket:     s.bucket,
		Service:    s.service,
		KeysOrUrls: []string{rawURL},
	}
	var err error
	if useManage {
		_, err = s.client.DeletePlatformObjects(callCtx, &static.DeletePlatformObjectsRequest{
			TenantId: optionalTenantPtr(tenantID),
			Request:  inner,
		})
	} else {
		_, err = s.client.DeleteObjects(callCtx, inner)
	}
	if err != nil {
		return fmt.Errorf("删除对象失败: %w", err)
	}
	return nil
}

// PresignGet 从批量授权结果提取单个文件的访问地址。
func (s *StaticStore) PresignGet(ctx context.Context, rawURL string, expiry time.Duration) (string, error) {
	m, err := s.PresignGetMany(ctx, []string{rawURL}, expiry)
	if err != nil {
		return "", err
	}
	presignedURL, ok := m[rawURL]
	if !ok || presignedURL == "" {
		return "", fmt.Errorf("未获取到预签名 URL: %s", rawURL)
	}
	return presignedURL, nil
}

// PresignGetMany 按受控分批调用 base-static 批量获取预签名 URL，避免逐条 PresignGet 往返并兼容单次大页列表。
func (s *StaticStore) PresignGetMany(ctx context.Context, urls []string, expiry time.Duration) (map[string]string, error) {
	if len(urls) == 0 {
		return nil, nil
	}
	var merged map[string]string
	for batch := range slices.Chunk(urls, 200) {
		reply, err := s.privateFileAccess(ctx, &static.GetPrivateFileAccessRequest{
			Bucket:     s.bucket,
			Service:    s.service,
			KeysOrUrls: batch,
			Expires:    lo.ToPtr(int32(expiry.Seconds())),
		})
		if err != nil {
			return nil, fmt.Errorf("获取预签名 URL 失败: %w", err)
		}
		for raw, signed := range reply.GetUrls() {
			if merged == nil {
				merged = make(map[string]string, len(urls))
			}
			merged[raw] = signed
		}
	}
	return merged, nil
}

// 平台和租户签名操作使用独立响应，仅复用读取签名结果所需的字段。
type fileAccess interface {
	GetUrls() map[string]string
	GetStatus() string
	GetTotal() int32
	GetSucceeded() int32
	GetFailed() int32
	GetErrors() map[string]string
}

// privateFileAccess 按调用范围选择平台或租户的私有文件授权接口。
func (s *StaticStore) privateFileAccess(ctx context.Context, inner *static.GetPrivateFileAccessRequest) (fileAccess, error) {
	useManage, tenantID, callCtx := staticCallScope(ctx, false)
	if useManage {
		return s.client.GetPlatformPrivateFileAccess(callCtx, &static.GetPlatformPrivateFileAccessRequest{
			TenantId: optionalTenantPtr(tenantID),
			Request:  inner,
		})
	}
	return s.client.GetPrivateFileAccess(callCtx, inner)
}

// GetSize 通过受众对应的元数据接口读取文件大小。
func (s *StaticStore) GetSize(ctx context.Context, rawURL string) (int64, error) {
	useManage, tenantID, callCtx := staticCallScope(ctx, false)
	inner := &static.GetFileMetadataRequest{
		Bucket:   s.bucket,
		Service:  s.service,
		KeyOrUrl: rawURL,
	}
	var (
		reply interface{ GetSize() int64 }
		err   error
	)
	if useManage {
		reply, err = s.client.GetPlatformFileMetadata(callCtx, &static.GetPlatformFileMetadataRequest{
			TenantId: optionalTenantPtr(tenantID),
			Request:  inner,
		})
	} else {
		reply, err = s.client.GetFileMetadata(callCtx, inner)
	}
	if err != nil {
		return 0, fmt.Errorf("获取文件大小失败: %w", err)
	}
	return reply.GetSize(), nil
}

// Host 返回文件服务配置的公开主机名。
func (s *StaticStore) Host() string {
	return s.host
}

// splitKeyToDirAndFilename 将 key 拆分为目录和文件名
// 如 "shared-ai/message/content/2026/03/15/abc.json.gz" → ("shared-ai/message/content/2026/03/15", "abc.json.gz")
func splitKeyToDirAndFilename(key string) (string, string) {
	idx := strings.LastIndex(key, "/")
	if idx < 0 {
		return "", key
	}
	return key[:idx], key[idx+1:]
}

// buildAccessURL 从预签名上传 URL 和 cdnHost 构建干净的访问 URL
// 预签名 URL: https://s3.endpoint.com/tenantDir/service/dir/uuid.ext?X-Amz-...
// cdnHost: https://cdn.example.com
// 返回: https://cdn.example.com/tenantDir/service/dir/uuid.ext
func buildAccessURL(presignedURL, cdnHost string) string {
	parsed, err := url.Parse(presignedURL)
	if err != nil {
		return presignedURL
	}

	path := parsed.Path
	if cdnHost != "" {
		cdnHost = strings.TrimSuffix(cdnHost, "/")
		if !strings.HasPrefix(cdnHost, "http://") && !strings.HasPrefix(cdnHost, "https://") {
			cdnHost = "https://" + cdnHost
		}
		return cdnHost + path
	}

	return parsed.Scheme + "://" + parsed.Host + path
}
