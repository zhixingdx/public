package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/internal/otlp"
	"github.com/zhixingdx/public/pkg/logger"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/metrics"
	"github.com/zhixingdx/public/pkg/trace"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// NewTelemetry 在 Wire 装配之前注册本次进程的观测信号。先释放业务依赖，再执行返回的关闭函数。
func NewTelemetry(conf *config.Config) (log.Logger, func(), error) {
	if conf.GetServer() == nil {
		return nil, nil, errors.New("初始化遥测需要 server 配置")
	}
	res := otlp.NewResource(conf.Server)
	l, stopLog, err := logger.Open(conf, res)
	if err != nil {
		return nil, nil, fmt.Errorf("初始化日志: %w", err)
	}
	var stops []func(context.Context) error
	if stopLog != nil {
		stops = append(stops, stopLog)
	}
	closeAll := sync.OnceFunc(func() {
		ctx, cancel := context.WithTimeout(context.Background(), otlp.ShutdownTimeout)
		defer cancel()
		if err := shutdownSignals(ctx, stops); err != nil {
			fmt.Fprintln(os.Stderr, "遥测关闭失败:", err)
		}
	})
	var tp *sdktrace.TracerProvider
	if conf.Trace != nil {
		tp, err = trace.NewTracerProvider(conf.Trace, res)
		if err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("初始化追踪: %w", err)
		}
		stops = append(stops, tp.Shutdown)
	}
	if conf.Metrics != nil {
		stopMeter, err := metrics.Open(conf.Metrics, res)
		if err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("初始化指标: %w", err)
		}
		stops = append(stops, stopMeter)
	}
	if tp != nil {
		otel.SetTracerProvider(tp)
	}
	return l, closeAll, nil
}

// shutdownSignals 让信号共用同一总预算。有些 SDK 会先等待已有导出结束，再检查 context。
func shutdownSignals(ctx context.Context, stops []func(context.Context) error) error {
	results := make(chan error, len(stops))
	for _, stop := range stops {
		go func() { results <- stop(ctx) }()
	}
	var err error
	for range stops {
		select {
		case e := <-results:
			err = errors.Join(err, e)
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
	return err
}
