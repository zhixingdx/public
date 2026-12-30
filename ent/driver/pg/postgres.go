// Package pg 提供带统一连接预算、连通性校验与可选追踪的 PostgreSQL Ent 驱动构造。
package pg

import (
	"context"
	stdsql "database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/ent/driver/pool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	// init postgres driver
	_ "github.com/lib/pq"
)

type tracedDriver struct {
	dialect.Driver
	db *stdsql.DB
}

func (d *tracedDriver) DB() *stdsql.DB { return d.db }

// OpenPostgreSQLDriver 创建采用公共连接预算、连通性探针与可选追踪的 PostgreSQL Ent driver，失败时返回可恢复错误。
func OpenPostgreSQLDriver(conf *config.Database) (dialect.Driver, func(), error) {
	if conf == nil {
		return nil, nil, errors.New("database 配置不能为空")
	}
	if strings.TrimSpace(conf.Source) == "" {
		return nil, nil, errors.New("database.source 不能为空")
	}
	driverName := strings.ToLower(strings.TrimSpace(conf.Driver))
	if driverName == "" {
		driverName = dialect.Postgres
	}
	if driverName != dialect.Postgres {
		return nil, nil, fmt.Errorf("不支持的 PostgreSQL 驱动类型 %q", conf.Driver)
	}
	drv, err := entsql.Open(dialect.Postgres, conf.Source)
	if err != nil {
		return nil, nil, fmt.Errorf("连接 PostgreSQL 失败: %w", err)
	}
	if err := pool.Apply(drv.DB(), conf); err != nil {
		_ = drv.Close()
		return nil, nil, fmt.Errorf("配置 PostgreSQL 连接池失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := drv.DB().PingContext(ctx); err != nil {
		_ = drv.Close()
		return nil, nil, fmt.Errorf("探活 PostgreSQL 失败: %w", err)
	}
	cleanup := func() { _ = drv.Close() }
	if !conf.IsTrace {
		return drv, cleanup, nil
	}
	wrapped := dialect.DebugWithContext(drv, func(ctx context.Context, i ...any) {
		tracer := otel.Tracer("ent")
		_, span := tracer.Start(ctx,
			"postgres",
			trace.WithAttributes(
				attribute.String("db.statement", fmt.Sprint(i...)),
				attribute.String("db.system", "postgres"),
			),
			trace.WithSpanKind(trace.SpanKindClient),
		)
		span.End()
	})
	return &tracedDriver{Driver: wrapped, db: drv.DB()}, cleanup, nil
}
