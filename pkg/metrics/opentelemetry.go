package metrics

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/internal/otlp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

var meterName atomic.Pointer[string]

// Open 注册进程指标并将本次 Provider 的关停交给应用。
func Open(conf *config.Metrics, res *resource.Resource) (func(context.Context) error, error) {
	transport, err := otlp.Parse(conf.GetEndpoint(), conf.GetInsecure(), conf.GetHeaders(), otlp.Auth{})
	if err != nil {
		return nil, err
	}
	timeout := conf.Timeout
	if timeout == 0 {
		timeout = 6
	}
	interval := conf.Interval
	if interval == 0 {
		interval = 20
	}
	otlpOptions := []otlpmetricgrpc.Option{
		otlpmetricgrpc.WithEndpoint(transport.Endpoint),
		otlpmetricgrpc.WithDialOption(transport.DialOptions()...),
		otlpmetricgrpc.WithHeaders(transport.Headers),
		otlpmetricgrpc.WithTimeout(time.Duration(timeout) * time.Second),
	}
	// 创建 OTLP gRPC metrics exporter
	metricsExporter, err := otlpmetricgrpc.New(context.Background(), otlpOptions...)
	if err != nil {
		return nil, err
	}
	// 指标专属维度不写入日志和追踪。
	res = withMetricLabels(res, conf)
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricsExporter, sdkmetric.WithInterval(time.Duration(interval)*time.Second))),
		sdkmetric.WithResource(res),
	)
	service, _ := res.Set().Value(semconv.ServiceNameKey)
	name := service.AsString()
	meterName.Store(&name)
	otel.SetMeterProvider(provider)
	return provider.Shutdown, nil
}

// withMetricLabels 只在配置额外维度时扩展公共资源。即使本机没有 Pod 或容器信息，也禁止用标签伪造。
func withMetricLabels(res *resource.Resource, conf *config.Metrics) *resource.Resource {
	if conf.Namespace == "" && conf.Subsystem == "" && len(conf.Labels) == 0 {
		return res
	}
	attrs := res.Attributes()
	if conf.Namespace != "" {
		attrs = append(attrs, attribute.String("namespace", conf.Namespace))
	}
	if conf.Subsystem != "" {
		attrs = append(attrs, attribute.String("subsystem", conf.Subsystem))
	}
	for k, v := range conf.Labels {
		prefix, _, dotted := strings.Cut(k, ".")
		if dotted {
			switch prefix {
			case "service", "deployment", "host", "container", "k8s":
				continue
			}
		}
		attrs = append(attrs, attribute.String(k, v))
	}
	return resource.NewSchemaless(attrs...)
}

// GetMeter 按当前 Provider 创建表计。未启用指标时 SDK 提供空实现。
func GetMeter(conf *config.Metrics) metric.Meter {
	name := conf.GetService()
	if fallback := meterName.Load(); name == "" && fallback != nil {
		name = *fallback
	}
	return otel.GetMeterProvider().Meter(name)
}
