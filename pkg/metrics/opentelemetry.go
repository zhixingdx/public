package metrics

import (
	"context"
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
	semconv "go.opentelemetry.io/otel/semconv/v1.4.0"
)

var meterName atomic.Pointer[string]

// SetMeterProvider 设置全局 MeterProvider
func SetMeterProvider(conf *config.Metrics) error {
	_, err := Open(conf)
	return err
}

// Open 注册全局指标并返回本次创建的 Provider 的关闭函数。
func Open(conf *config.Metrics) (func(context.Context) error, error) {
	mp, err := NewMeterProvider(conf)
	if err != nil {
		return nil, err
	}
	name := conf.Service
	meterName.Store(&name)
	otel.SetMeterProvider(mp)
	return mp.Shutdown, nil
}

// NewMeterProvider 创建新的 MeterProvider
func NewMeterProvider(conf *config.Metrics) (*sdkmetric.MeterProvider, error) {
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
	// 构建资源属性，环境标识使用 OTel 语义约定 deployment.environment
	attrs := []attribute.KeyValue{
		semconv.ServiceNameKey.String(conf.Service),
	}
	if conf.Env != "" {
		attrs = append(attrs, semconv.DeploymentEnvironmentKey.String(conf.Env))
	}
	if conf.Namespace != "" {
		attrs = append(attrs, attribute.String("namespace", conf.Namespace))
	}
	if conf.Subsystem != "" {
		attrs = append(attrs, attribute.String("subsystem", conf.Subsystem))
	}

	// 添加自定义标签
	for k, v := range conf.Labels {
		attrs = append(attrs, attribute.String(k, v))
	}

	// 创建资源
	res, err := resource.New(context.Background(), resource.WithAttributes(attrs...))
	if err != nil {
		return nil, err
	}

	// 创建 MeterProvider
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricsExporter, sdkmetric.WithInterval(time.Duration(interval)*time.Second))),
		sdkmetric.WithResource(res),
	)
	return provider, nil
}

// GetMeter 按当前 Provider 创建表计。未启用指标时 SDK 提供空实现。
func GetMeter(conf *config.Metrics) metric.Meter {
	name := conf.GetService()
	if fallback := meterName.Load(); name == "" && fallback != nil {
		name = *fallback
	}
	return otel.GetMeterProvider().Meter(name)
}
