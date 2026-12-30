package rpcclient

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-kratos/kratos/contrib/otel/v3/tracing"
	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/rpcconv"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/code"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type streamMetrics struct {
	duration   rpcconv.ClientCallDuration
	firstFrame metric.Float64Histogram
	calls      metric.Int64Counter
}

// newStreamMetrics 在连接创建时注册表计，长流按秒分桶。
func newStreamMetrics(meter metric.Meter) (*streamMetrics, error) {
	duration, err := rpcconv.NewClientCallDuration(meter)
	if err != nil {
		return nil, err
	}
	first, err := meter.Float64Histogram("pivot.rpc.client.stream.first_frame.duration", metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120))
	if err != nil {
		return nil, err
	}
	calls, err := meter.Int64Counter("pivot.rpc.client.stream.calls", metric.WithUnit("{call}"))
	if err != nil {
		return nil, err
	}
	return &streamMetrics{duration: duration, firstFrame: first, calls: calls}, nil
}

type streamCall struct {
	ctx                context.Context
	span               trace.Span
	start              time.Time
	metrics            *streamMetrics
	attrs              []attribute.KeyValue
	mu                 sync.Mutex
	received, finished bool
}

// streamClientInterceptor 仅在建流时进入原中间件链。追踪跨越后续收发，保持原有 Kratos 传播格式。
func streamClientInterceptor(chained middleware.Middleware, metrics *streamMetrics) grpc.StreamClientInterceptor {
	tracer := otel.Tracer("pivot.rpcclient")
	propagator := propagation.NewCompositeTextMapPropagator(tracing.Metadata{}, propagation.Baggage{}, propagation.TraceContext{})
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		start := time.Now()
		tr := &clientTransport{endpoint: cc.Target(), operation: method, reqHeader: headerCarrier{}, replyHeader: headerCarrier{}}
		ctx = transport.NewClientContext(ctx, tr)
		// 只有生成客户端声明的静态方法可作维度，动态路径不能进入时序与追踪名称。
		name := "_OTHER"
		for _, opt := range opts {
			if _, ok := opt.(grpc.StaticMethodCallOption); ok {
				name = strings.TrimPrefix(method, "/")
				break
			}
		}
		attrs := []attribute.KeyValue{semconv.RPCSystemNameGRPC, semconv.RPCMethod(name)}
		_, address, _ := strings.Cut(cc.CanonicalTarget(), ":///")
		if host, port, err := net.SplitHostPort(address); err == nil && host != "" {
			if n, e := strconv.ParseUint(port, 10, 16); e == nil {
				attrs = append(attrs, semconv.ServerAddress(host), semconv.ServerPort(int(n)))
			}
		}
		ctx, span := tracer.Start(ctx, name, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
		call := &streamCall{ctx: ctx, span: span, start: start, metrics: metrics, attrs: attrs}
		var stream grpc.ClientStream
		h := chained(func(ctx context.Context, _ any) (any, error) {
			propagator.Inject(ctx, tr.reqHeader)
			ctx = appendCarrierToOutgoing(ctx, tr.reqHeader)
			cs, err := streamer(ctx, desc, cc, method, append(slices.Clip(opts), grpc.OnFinish(call.finish))...)
			stream = cs
			return cs, err
		})
		if _, err := h(ctx, nil); err != nil {
			// 本地拒绝可能没有进入 gRPC。底层建流失败也可能已调用 OnFinish。
			call.finish(err)
			return nil, err
		}
		return &observedStream{ClientStream: stream, call: call}, nil
	}
}

type observedStream struct {
	grpc.ClientStream
	call *streamCall
}

// RecvMsg 只采首个成功解码的响应。发送侧 EOF 和 CloseSend 都不代表接收完成。
func (s *observedStream) RecvMsg(m any) error {
	err := s.ClientStream.RecvMsg(m)
	if err == nil {
		s.call.firstFrame()
	}
	return err
}

// firstFrame 与异步取消互斥，已结束的流不再追加首帧事件。
func (c *streamCall) firstFrame() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.received || c.finished {
		return
	}
	c.received = true
	now := time.Now()
	c.span.AddEvent("first_frame", trace.WithTimestamp(now))
	c.metrics.firstFrame.Record(c.ctx, now.Sub(c.start).Seconds(), metric.WithAttributes(c.attrs...))
}

// finish 按 gRPC 的最终状态收尾一次。正常接收 EOF 在 OnFinish 中已经转换为 nil。
func (c *streamCall) finish(err error) {
	c.mu.Lock()
	if c.finished {
		c.mu.Unlock()
		return
	}
	c.finished = true
	received := c.received
	c.mu.Unlock()
	end := time.Now()
	result := status.Code(err)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		result = status.FromContextError(err).Code()
	}
	outcome := "failed"
	switch result {
	case codes.OK:
		outcome = "completed"
	case codes.DeadlineExceeded:
		outcome = "timeout"
	case codes.Canceled:
		// 对端返回 Canceled 时本地上下文可能仍有效，不能归为本地主动取消。
		if errors.Is(c.ctx.Err(), context.Canceled) {
			outcome = "canceled"
		}
	}
	// 非法状态码不得作为任意数字扩张指标维度。
	if result > codes.Unauthenticated {
		result = codes.Unknown
	}
	label := code.Code(result).String()
	attrs := append(slices.Clip(c.attrs), semconv.RPCStatusCode(label), attribute.String("pivot.stream.outcome", outcome), attribute.Bool("pivot.stream.received_frame", received))
	if err != nil {
		attrs = append(attrs, semconv.ErrorTypeKey.String(label))
		c.span.SetStatus(otelcodes.Error, label)
	}
	c.span.SetAttributes(attrs...)
	labels := metric.WithAttributes(attrs...)
	c.metrics.duration.Inst().Record(c.ctx, end.Sub(c.start).Seconds(), labels)
	c.metrics.calls.Add(c.ctx, 1, labels)
	c.span.End(trace.WithTimestamp(end))
}
