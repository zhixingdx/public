package metrics

import (
	"github.com/go-kratos/kratos/contrib/otel/v3/metrics"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/zhixingdx/public/api/config/v1"
	ymetrics "github.com/zhixingdx/public/pkg/metrics"
	"go.opentelemetry.io/otel/metric"
)

func CreateServerMiddleware(conf *config.Metrics) middleware.Middleware {
	requests, seconds := GetDefaultMetrics(conf)
	return metrics.Server(
		metrics.WithSeconds(seconds),
		metrics.WithRequests(requests),
	)
}

func CreateClientMiddleware(conf *config.Metrics) middleware.Middleware {
	requests, seconds := instruments(conf, metrics.DefaultClientRequestsCounterName, metrics.DefaultClientSecondsHistogramName)
	return metrics.Client(
		metrics.WithSeconds(seconds),
		metrics.WithRequests(requests),
	)
}

// GetDefaultMetrics 获取当前 Provider 的服务端指标。SDK 会按表计和指标名复用实例。
func GetDefaultMetrics(conf *config.Metrics) (metric.Int64Counter, metric.Float64Histogram) {
	return instruments(conf, metrics.DefaultServerRequestsCounterName, metrics.DefaultServerSecondsHistogramName)
}

func instruments(conf *config.Metrics, countName, secondsName string) (metric.Int64Counter, metric.Float64Histogram) {
	meter := ymetrics.GetMeter(conf)
	requests, err := metrics.DefaultRequestsCounter(meter, countName)
	if err != nil {
		panic(err)
	}
	seconds, err := metrics.DefaultSecondsHistogram(meter, secondsName)
	if err != nil {
		panic(err)
	}
	return requests, seconds
}
