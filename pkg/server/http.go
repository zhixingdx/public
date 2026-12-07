// Package server 提供平台统一的 HTTP 服务装配与本地化错误出口。
package server

import (
	"errors"
	stdhttp "net/http"

	kratosjson "github.com/go-kratos/kratos/contrib/encoding/json/v3"
	"github.com/go-kratos/kratos/contrib/otel/v3/metrics"
	_ "github.com/go-kratos/kratos/v3/encoding/protojson"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/middleware/logging"
	"github.com/go-kratos/kratos/v3/middleware/metadata"
	"github.com/go-kratos/kratos/v3/middleware/recovery"
	"github.com/go-kratos/kratos/v3/transport/http"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/logger/kratoslog"
	ymetrics "github.com/zhixingdx/public/pkg/middleware/metrics"
	"github.com/zhixingdx/public/pkg/middleware/trace"
	"google.golang.org/grpc/status"
)

func init() {
	kratosjson.MarshalOptions.UseProtoNames = true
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
					cloned.Message = commonLang.GetParameterErrorMsg(req.Context())
					err = cloned
				}
			case isGRPCStatusError(err):
				classified := kerrors.FromError(err)
				if classified.Code >= stdhttp.StatusInternalServerError && classified.Code != stdhttp.StatusServiceUnavailable {
					cloned := kerrors.Clone(classified)
					cloned.Message = commonLang.GetRequestErrorMsg(req.Context())
					err = cloned
				} else {
					err = classified
				}
			default:
				err = fault.ErrorInternalServerError("%s", commonLang.GetRequestErrorMsg(req.Context()))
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

// CreateHTTPServer 创建采用统一中间件与默认选项的 HTTP 服务。
func CreateHTTPServer(conf *config.ServerItem, traceConf *config.Trace, logger log.Logger, ms ...middleware.Middleware) *http.Server {
	return CreateHTTPServerWithOptions(conf, traceConf, logger, nil, ms...)
}

// CreateHTTPServerWithOptions 在统一中间件基线之上注入服务级 HTTP 选项。
func CreateHTTPServerWithOptions(conf *config.ServerItem, traceConf *config.Trace, logger log.Logger, extraOptions []http.ServerOption, ms ...middleware.Middleware) *http.Server {
	if conf == nil || conf.Addr == "" {
		return nil
	}
	if conf.GetMtls() != nil {
		panic("mtls 仅用于 server.grpc")
	}
	opts := []http.ServerOption{}
	opts = append(opts, http.Address(conf.Addr))
	if conf.Network != "" {
		opts = append(opts, http.Network(conf.Network))
	}

	if conf.Timeout != nil {
		opts = append(opts, http.Timeout(conf.Timeout.AsDuration()))
	}

	use := []middleware.Middleware{}

	use = append(use, recovery.Recovery())

	if conf.IsTrace {
		use = append(use, trace.CreateMiddleware(conf, traceConf)...)
	}

	if conf.IsLog {
		use = append(use, logging.Server(log.AsSlog(logger)))
	}

	if conf.IsMetrics {
		metricRequests, metricSeconds := ymetrics.GetDefaultMetrics(nil)
		use = append(use, metrics.Server(
			metrics.WithSeconds(metricSeconds),
			metrics.WithRequests(metricRequests),
		))
	}

	use = append(use, metadata.Server())

	if len(ms) > 0 {
		use = append(use, ms...)
	}

	opts = append(opts, http.Middleware(use...))
	opts = append(opts, extraOptions...)

	srv := http.NewServer(opts...)
	if conf.IsMetrics {
		srv.Handle("/metrics", promhttp.Handler())
	}
	return srv
}
