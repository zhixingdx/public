// Package trace opentelemetry
package trace

import (
	"context"

	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/internal/otlp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
)

// NewTracerProvider 复用进程资源，注册与关闭由应用托管。
func NewTracerProvider(conf *config.Trace, res *resource.Resource) (*tracesdk.TracerProvider, error) {
	auth := conf.GetAuth()
	transport, err := otlp.Parse(conf.GetEndpoint(), conf.GetInsecure(), conf.GetHeaders(), otlp.Auth{
		Token: auth.GetToken(), Username: auth.GetName(), Password: auth.GetPassword(),
	})
	if err != nil {
		return nil, err
	}
	otlpOptions := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(transport.Endpoint),
		otlptracegrpc.WithDialOption(transport.DialOptions()...),
		otlptracegrpc.WithHeaders(transport.Headers),
	}
	exp, err := otlptracegrpc.New(context.Background(), otlpOptions...)
	if err != nil {
		return nil, err
	}
	rate := 1.0
	if conf.SamplingRate > 0 {
		rate = float64(conf.SamplingRate)
	}

	return tracesdk.NewTracerProvider(
		tracesdk.WithSampler(tracesdk.ParentBased(tracesdk.TraceIDRatioBased(rate))),
		tracesdk.WithBatcher(exp),
		tracesdk.WithResource(res),
	), nil
}
