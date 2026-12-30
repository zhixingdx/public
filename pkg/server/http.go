// Package server 提供平台统一的 HTTP 服务装配与本地化错误出口。
package server

import (
	"context"
	"encoding/json"
	"errors"
	stdhttp "net/http"
	"net/netip"
	"strings"

	"github.com/zhixingdx/public/pkg/middleware/meta"

	_ "github.com/go-kratos/kratos/contrib/encoding/json/v3"
	"github.com/go-kratos/kratos/contrib/otel/v3/metrics"
	_ "github.com/go-kratos/kratos/v3/encoding/protojson"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/middleware/logging"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	"github.com/go-kratos/kratos/v3/transport/http"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	ymetrics "github.com/zhixingdx/public/pkg/middleware/metrics"
	"github.com/zhixingdx/public/pkg/middleware/tenantvalidity"
	"github.com/zhixingdx/public/pkg/middleware/trace"
	"google.golang.org/grpc/status"
)

// DefaultMaxRequestBodyBytes 是管理端与门户 HTTP 单次请求体的默认最大字节数（4 MiB）。
const DefaultMaxRequestBodyBytes int64 = 4 << 20

// SanitizeTransportLogger 使用原生 FilterKey 过滤传输层日志中的 args、request 与 panic 字段，防止凭据或业务载荷落盘。
func SanitizeTransportLogger(logger log.Logger) log.Logger {
	if logger == nil {
		return nil
	}
	return log.NewFilter(logger, log.FilterKey("args", "request", "panic"))
}

// RequestLangs 提取 HTTP 请求头中的多语言偏好，供鉴权/元数据中间件执行前的早期错误响应选择译文。
func RequestLangs(r *stdhttp.Request) []string {
	if r == nil {
		return nil
	}
	var langs []string
	for _, key := range []string{"x-md-global-language", "Accept-Language"} {
		for _, part := range strings.Split(r.Header.Get(key), ",") {
			if tag := strings.TrimSpace(strings.SplitN(part, ";", 2)[0]); tag != "" {
				langs = append(langs, tag)
			}
		}
	}
	return langs
}

// LocalizedHTTPErrorEncoder 统一收敛 HTTP 解码阶段（CODEC）与未分类内部错误的响应文本，防止底层反序列化、SQL 或 SDK 原文泄露。
func LocalizedHTTPErrorEncoder(commonLang *lang.CommonLang) http.EncodeErrorFunc {
	return func(w stdhttp.ResponseWriter, req *stdhttp.Request, err error) {
		if commonLang != nil && err != nil {
			var ke *kerrors.Error
			switch {
			case errors.As(err, &ke):
				if ke.Code == stdhttp.StatusBadRequest && ke.Reason == "CODEC" {
					cloned := kerrors.Clone(ke)
					cloned.Message = commonLang.GetParameterErrorMsg(req.Context(), RequestLangs(req)...)
					err = cloned
				}
			case isGRPCStatusError(err):
				classified := kerrors.FromError(err)
				if classified.Code >= stdhttp.StatusInternalServerError && classified.Code != stdhttp.StatusServiceUnavailable {
					cloned := kerrors.Clone(classified)
					cloned.Message = commonLang.GetRequestErrorMsg(req.Context(), RequestLangs(req)...)
					err = cloned
				} else {
					err = classified
				}
			default:
				err = fault.ErrorInternalServerError("%s", commonLang.GetRequestErrorMsg(req.Context(), RequestLangs(req)...))
			}
		}
		http.DefaultErrorEncoder(w, req, err)
	}
}

func isGRPCStatusError(err error) bool {
	_, ok := status.FromError(err)
	return ok
}

// WithLocalizedErrors 返回挂载统一多语言 HTTP 错误编码器的 ServerOption。
func WithLocalizedErrors(commonLang *lang.CommonLang) http.ServerOption {
	return http.ErrorEncoder(LocalizedHTTPErrorEncoder(commonLang))
}

type httpBuildOptions struct {
	projected        []string
	localToken       string
	contractRequests bool
	maxBodyBytes     int64
	disableBodyLimit bool
	tooLargeReason   string
	tooLargeMetadata map[string]string
	tooLargeMsgFn    func(context.Context, ...string) string
	filters          []http.FilterFunc
	serverOptions    []http.ServerOption
	middlewares      []middleware.Middleware
	validity         func(*http.Server, *config.ServerItem, *lang.CommonLang) error
}

// HTTPOption 配置平台标准 HTTP Server 装配参数。
type HTTPOption func(*httpBuildOptions)

// WithMaxBodyBytes 覆盖默认 4 MiB 单次 HTTP 请求体上限。
func WithMaxBodyBytes(maxBytes int64) HTTPOption {
	return func(o *httpBuildOptions) {
		o.maxBodyBytes = maxBytes
	}
}

// WithDisableBodyLimit 显式关闭内置 HTTP 请求体大小限制（仅用于自行流式消费特大请求体的端点）。
func WithDisableBodyLimit() HTTPOption {
	return func(o *httpBuildOptions) {
		o.disableBodyLimit = true
	}
}

// WithPayloadTooLargeReason 自定义 413 响应的业务错误原因码（默认 PAYLOAD_TOO_LARGE）。
func WithPayloadTooLargeReason(reason string) HTTPOption {
	return func(o *httpBuildOptions) {
		if trimmed := strings.TrimSpace(reason); trimmed != "" {
			o.tooLargeReason = trimmed
		}
	}
}

// WithPayloadTooLargeMetadata 为 413 响应附加结构化错误 metadata。
func WithPayloadTooLargeMetadata(md map[string]string) HTTPOption {
	return func(o *httpBuildOptions) {
		o.tooLargeMetadata = md
	}
}

// WithPayloadTooLargeMessageFunc 自定义 413 响应的多语言消息构造函数（默认使用 CommonLang.GetPayloadTooLargeMsg）。
func WithPayloadTooLargeMessageFunc(fn func(context.Context, ...string) string) HTTPOption {
	return func(o *httpBuildOptions) {
		o.tooLargeMsgFn = fn
	}
}

// WithLocalAccessTokenHeader 允许本入口读取一个受限令牌头。不会把原值写入传播元数据。
func WithLocalAccessTokenHeader(name string) HTTPOption {
	return func(o *httpBuildOptions) { o.localToken = strings.ToLower(name) }
}

// WithHTTPFilters 追加原生 Kratos HTTP Filter，与内置请求体限流 Filter 按顺序串联而不互相覆盖。
func WithHTTPFilters(filters ...http.FilterFunc) HTTPOption {
	return func(o *httpBuildOptions) {
		o.filters = append(o.filters, filters...)
	}
}

// WithHTTPServerOptions 追加底层 Kratos HTTP ServerOption。
func WithHTTPServerOptions(opts ...http.ServerOption) HTTPOption {
	return func(o *httpBuildOptions) {
		o.serverOptions = append(o.serverOptions, opts...)
	}
}

// WithHTTPMiddlewares 追加服务级 Kratos 中间件（按声明顺序挂在恢复、追踪、日志、指标与元数据中间件之后）。
func WithHTTPMiddlewares(ms ...middleware.Middleware) HTTPOption {
	return func(o *httpBuildOptions) {
		o.middlewares = append(o.middlewares, ms...)
	}
}

// WithTenantValidity 仅为当前 HTTP 入口接入租户期限检查。服务传入明确的豁免操作名，
// 有效期中间件在身份和资源租户解析后执行，不替代调用方的原有鉴权。
func WithTenantValidity(c *config.Config, exemptOperations ...string) HTTPOption {
	return WithTenantContinuity(c, nil, exemptOperations...)
}

// WithTenantContinuity 仅允许明确登记的收尾操作在自然到期后继续，业务层必须再核实原单归属。
// 订阅续期等无需核验期限的入口另传 exemptOperations，二者均不改变账号鉴权。
func WithTenantContinuity(c *config.Config, afterExpiry []string, exemptOperations ...string) HTTPOption {
	return func(o *httpBuildOptions) {
		o.validity = func(s *http.Server, listener *config.ServerItem, common *lang.CommonLang) error {
			return tenantvalidity.AttachWithContinuity(c, s, listener, common, afterExpiry, exemptOperations...)
		}
	}
}

// NewHTTPServer 使用 Kratos 原生 Filter/RequestDecoder 与标准库 MaxBytesReader 创建零 panic、带脱敏恢复和默认 4 MiB 四语种 413 限流的 HTTP 服务。
func NewHTTPServer(
	conf *config.ServerItem,
	traceConf *config.Trace,
	logger log.Logger,
	commonLang *lang.CommonLang,
	opts ...HTTPOption,
) (*http.Server, error) {
	if conf == nil || strings.TrimSpace(conf.Addr) == "" {
		return nil, nil
	}
	if conf.GetMtls() != nil {
		return nil, errors.New("mtls 仅用于内网 server.grpc")
	}
	if conf.GetAccess() != nil {
		return nil, errors.New("access 仅用于内网 server.grpc")
	}

	cfg := httpBuildOptions{
		maxBodyBytes:   DefaultMaxRequestBodyBytes,
		tooLargeReason: fault.ErrorReason_PAYLOAD_TOO_LARGE.String(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	resolveTooLargeMsg := func(r *stdhttp.Request) string {
		langs := RequestLangs(r)
		if cfg.tooLargeMsgFn != nil {
			return cfg.tooLargeMsgFn(r.Context(), langs...)
		}
		if commonLang != nil {
			return commonLang.GetPayloadTooLargeMsg(r.Context(), langs...)
		}
		return "Request body exceeds the maximum allowed size"
	}

	if cfg.contractRequests {
		contractDecoders(commonLang, cfg.tooLargeReason, cfg.tooLargeMetadata, resolveTooLargeMsg)(&cfg)
	}

	var filters []http.FilterFunc
	if !cfg.disableBodyLimit && cfg.maxBodyBytes > 0 {
		maxBytes := cfg.maxBodyBytes
		reason := cfg.tooLargeReason
		md := cfg.tooLargeMetadata
		filters = append(filters, func(next stdhttp.Handler) stdhttp.Handler {
			return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
				// WebSocket 升级请求不包裹请求流且不替换 ResponseWriter，确保原生 http.Hijacker 可用。
				if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
					next.ServeHTTP(w, r)
					return
				}
				if r.ContentLength > maxBytes {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(stdhttp.StatusRequestEntityTooLarge)
					body := map[string]any{
						"code":    stdhttp.StatusRequestEntityTooLarge,
						"reason":  reason,
						"message": resolveTooLargeMsg(r),
					}
					if len(md) > 0 {
						body["metadata"] = md
					}
					_ = json.NewEncoder(w).Encode(body)
					return
				}
				if r.Body != nil && r.Body != stdhttp.NoBody {
					r.Body = stdhttp.MaxBytesReader(w, r.Body, maxBytes)
				}
				next.ServeHTTP(w, r)
			})
		})
	}
	filters = append(filters, cfg.filters...)

	serverOpts := make([]http.ServerOption, 0, 6+len(cfg.serverOptions))
	if len(filters) > 0 {
		serverOpts = append(serverOpts, http.Filter(filters...))
	}
	if !cfg.disableBodyLimit && cfg.maxBodyBytes > 0 {
		reason := cfg.tooLargeReason
		md := cfg.tooLargeMetadata
		serverOpts = append(serverOpts, http.RequestDecoder(func(r *stdhttp.Request, v any) error {
			err := http.DefaultRequestDecoder(r, v)
			if err == nil {
				return nil
			}
			var maxBytesErr *stdhttp.MaxBytesError
			if errors.As(err, &maxBytesErr) || strings.Contains(err.Error(), "http: request body too large") {
				ke := kerrors.New(stdhttp.StatusRequestEntityTooLarge, reason, resolveTooLargeMsg(r))
				if len(md) > 0 {
					ke = ke.WithMetadata(md)
				}
				return ke
			}
			return err
		}))
	}
	if commonLang != nil {
		serverOpts = append(serverOpts, WithLocalizedErrors(commonLang))
	}
	serverOpts = append(serverOpts, http.ResponseEncoder(jsonResponse(cfg.projected)))
	serverOpts = append(serverOpts, cfg.serverOptions...)

	if name := cfg.localToken; name != "" {
		key, ok := strings.CutPrefix(name, "x-md-global-")
		key, suffix := strings.CutSuffix(key, "-access-token")
		if !ok || !suffix || !meta.ValidWorkloadName(key) {
			return nil, errors.New("仅允许 x-md-global-<名称>-access-token 形式的本跳令牌头")
		}
	}
	srv := buildKratosHTTPServer(conf, traceConf, logger, serverOpts, cfg.middlewares...)
	// Kratos Filter 选项互相覆盖，统一包在最终 Handler 外，手写路由也经过同一入口。
	srv.Handler = auth.HTTPMetadata(srv.Handler, cfg.localToken)
	if cfg.validity != nil {
		if err := cfg.validity(srv, conf, commonLang); err != nil {
			return nil, err
		}
	}
	return srv, nil
}

func buildKratosHTTPServer(conf *config.ServerItem, traceConf *config.Trace, logger log.Logger, extraOptions []http.ServerOption, ms ...middleware.Middleware) *http.Server {
	filteredLogger := SanitizeTransportLogger(logger)
	slogLogger := log.AsSlog(filteredLogger)

	opts := []http.ServerOption{http.Address(conf.Addr)}
	if conf.Network != "" {
		opts = append(opts, http.Network(conf.Network))
	}
	if conf.Timeout != nil {
		opts = append(opts, http.Timeout(conf.Timeout.AsDuration()))
	}

	var use []middleware.Middleware
	if conf.IsTrace {
		use = append(use, trace.CreateMiddleware(conf, traceConf)...)
	}
	if conf.IsLog {
		use = append(use, logging.Server(slogLogger))
	}
	if conf.IsMetrics {
		metricRequests, metricSeconds := ymetrics.GetDefaultMetrics(nil)
		use = append(use, metrics.Server(
			metrics.WithSeconds(metricSeconds),
			metrics.WithRequests(metricRequests),
		))
	}
	// 每个请求只进入一次指标中间件；业务 panic 先恢复，再释放 BBR 并发配额。
	use = append(use, overload(), recovery.Recovery(recovery.WithLogger(slogLogger)), propagateLanguage)
	if len(ms) > 0 {
		use = append(use, ms...)
	}

	opts = append(opts, http.Middleware(use...))
	opts = append(opts, extraOptions...)

	srv := http.NewServer(opts...)
	if conf.IsMetrics {
		srv.Handle("/metrics", localMetrics(promhttp.Handler()))
	}
	return srv
}

// 业务端口只允许本机直连抓取。集群指标通过 OTLP 主动上报，不根据转发头授予访问。
func localMetrics(next stdhttp.Handler) stdhttp.Handler {
	return stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !peer.Addr().Unmap().IsLoopback() || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "" {
			stdhttp.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
