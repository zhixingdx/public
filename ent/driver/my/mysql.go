// Package my 提供带统一连接预算、能力门禁与可选追踪的 MySQL Ent 驱动构造。
package my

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

	// init mysql driver
	_ "github.com/go-sql-driver/mysql"
)

type tracedDriver struct {
	dialect.Driver
	db *stdsql.DB
}

func (d *tracedDriver) DB() *stdsql.DB { return d.db }

// OpenMySQLDriver 创建采用公共连接预算、最低版本能力门禁与可选追踪的 MySQL Ent driver，失败时返回可恢复错误。
func OpenMySQLDriver(conf *config.Database) (dialect.Driver, func(), error) {
	if conf == nil {
		return nil, nil, errors.New("database 配置不能为空")
	}
	if strings.TrimSpace(conf.Source) == "" {
		return nil, nil, errors.New("database.source 不能为空")
	}
	driverName := strings.ToLower(strings.TrimSpace(conf.Driver))
	if driverName == "" {
		driverName = dialect.MySQL
	}
	if driverName != dialect.MySQL {
		return nil, nil, fmt.Errorf("不支持的 MySQL 驱动类型 %q", conf.Driver)
	}
	drv, err := entsql.Open(dialect.MySQL, conf.Source)
	if err != nil {
		return nil, nil, fmt.Errorf("连接 MySQL 失败: %w", err)
	}
	if err := pool.Apply(drv.DB(), conf); err != nil {
		_ = drv.Close()
		return nil, nil, fmt.Errorf("配置 MySQL 连接池失败: %w", err)
	}
	// 公共 driver 在所有服务启动期执行同一能力门禁，避免低版本实例运行到批量写才暴露语法错误。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := ValidateServer(ctx, drv.DB()); err != nil {
		_ = drv.Close()
		return nil, nil, fmt.Errorf("校验 MySQL 服务端能力失败: %w", err)
	}
	cleanup := func() { _ = drv.Close() }
	if !conf.IsTrace {
		return drv, cleanup, nil
	}
	wrapped := dialect.DebugWithContext(drv, func(ctx context.Context, i ...any) {
		tracer := otel.Tracer("ent")
		_, span := tracer.Start(ctx,
			"mysql",
			trace.WithAttributes(
				attribute.String("db.statement", fmt.Sprint(i...)),
				attribute.String("db.system", "mysql"),
			),
			trace.WithSpanKind(trace.SpanKindClient),
		)
		span.End()
	})
	return &tracedDriver{Driver: wrapped, db: drv.DB()}, cleanup, nil
}
