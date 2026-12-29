// Package trace opentelemetry
package trace

import (
	"context"

	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/internal/otlp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/resource"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.4.0"
)

// SetTracerProvider _
func SetTracerProvider(conf *config.Trace) error {
	tp, err := NewTracerProvider(conf)
	if err != nil {
		return err
	}
	otel.SetTracerProvider(tp)
	return nil
}

// NewTracerProvider _
func NewTracerProvider(conf *config.Trace) (*tracesdk.TracerProvider, error) {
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

	attrs := []attribute.KeyValue{
		semconv.ServiceNameKey.String(conf.Service),
	}
	if conf.Env != "" {
		attrs = append(attrs, semconv.DeploymentEnvironmentKey.String(conf.Env))
	}

	return tracesdk.NewTracerProvider(
		tracesdk.WithSampler(tracesdk.ParentBased(tracesdk.TraceIDRatioBased(rate))),
		tracesdk.WithBatcher(exp),
		tracesdk.WithResource(resource.NewSchemaless(attrs...)),
	), nil
}
