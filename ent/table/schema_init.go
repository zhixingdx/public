package table

import (
	"context"
	stdsql "database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

// DefaultSchemaLockTimeout 是启动期抢占建表会话锁的默认最长等待时间。
const DefaultSchemaLockTimeout = 60 * time.Second

type sqlDBProvider interface {
	DB() *stdsql.DB
}

// pinnedConnDriver 将建表与索引补齐固定在持有会话级互斥锁的同一条 *sql.Conn 上执行，
// 防止 maxOpenConns=1 时持锁连接占满连接池导致后续 Schema.Create 取不到第二条连接而死锁。
type pinnedConnDriver struct {
	entsql.Conn
	conn    *stdsql.Conn
	dialect string
}

func (d *pinnedConnDriver) Dialect() string { return d.dialect }

func (d *pinnedConnDriver) Close() error { return nil }

func (d *pinnedConnDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &entsql.Tx{Conn: entsql.Conn{ExecQuerier: tx}, Tx: tx}, nil
}

// RunExclusiveSchemaInit 从 Ent SQL 驱动提取连接池并在单连接会话锁保护下串行执行建表与索引初始化闭包。
func RunExclusiveSchemaInit(
	ctx context.Context,
	drv dialect.Driver,
	lockKey string,
	fn func(context.Context, dialect.Driver) error,
) error {
	if drv == nil {
		return errors.New("数据库驱动不能为空")
	}
	if fn == nil {
		return nil
	}
	provider, ok := drv.(sqlDBProvider)
	if !ok || provider.DB() == nil {
		return fn(ctx, drv)
	}
	return RunExclusiveSchemaInitWithDB(ctx, provider.DB(), drv.Dialect(), lockKey, fn)
}

// RunExclusiveSchemaInitWithDB 在给定 *sql.DB 上借出唯一专用连接获取会话锁（MySQL GET_LOCK / PostgreSQL pg_advisory_lock），
// 并复用同一连接执行 fn，确保多副本并发冷启动串行执行 DDL 且兼容 maxOpenConns=1。
func RunExclusiveSchemaInitWithDB(
	ctx context.Context,
	db *stdsql.DB,
	dialectName string,
	lockKey string,
	fn func(context.Context, dialect.Driver) error,
) error {
	if db == nil {
		return errors.New("数据库连接池不能为空")
	}
	if fn == nil {
		return nil
	}
	key := strings.TrimSpace(lockKey)
	if key == "" {
		return errors.New("建表互斥锁名称不能为空")
	}
	normalizedDialect := strings.ToLower(strings.TrimSpace(dialectName))
	if normalizedDialect == "" {
		normalizedDialect = dialect.MySQL
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("获取建表专用连接失败: %w", err)
	}
	defer func() {
		_ = conn.Close()
	}()

	unlock, err := acquireSessionSchemaLock(ctx, conn, normalizedDialect, key)
	if err != nil {
		return err
	}
	defer unlock()

	pinned := &pinnedConnDriver{
		Conn:    entsql.Conn{ExecQuerier: conn},
		conn:    conn,
		dialect: normalizedDialect,
	}
	return fn(ctx, pinned)
}

func acquireSessionSchemaLock(ctx context.Context, conn *stdsql.Conn, dialectName, lockKey string) (func(), error) {
	switch dialectName {
	case dialect.MySQL:
		timeoutSec := int(DefaultSchemaLockTimeout.Seconds())
		if deadline, ok := ctx.Deadline(); ok {
			if rem := int(time.Until(deadline).Seconds()); rem > 0 && rem < timeoutSec {
				timeoutSec = rem
			}
		}
		// MySQL 8.0 限制 GET_LOCK 锁名最长 64 字符；使用 SHA2-256 拼接当前 DATABASE() 固定为 64 字符十六进制并按库隔离。
		const lockExpr = "SHA2(CONCAT('oipivot:schema_init:', ?, ':', COALESCE(DATABASE(), '')), 256)"
		var locked stdsql.NullInt64
		if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK("+lockExpr+", ?)", lockKey, timeoutSec).Scan(&locked); err != nil {
			return nil, fmt.Errorf("申请 MySQL 建表互斥锁 %q 失败: %w", lockKey, err)
		}
		if !locked.Valid || locked.Int64 != 1 {
			return nil, fmt.Errorf("申请 MySQL 建表互斥锁 %q 超时", lockKey)
		}
		return func() {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			var released stdsql.NullInt64
			_ = conn.QueryRowContext(releaseCtx, "SELECT RELEASE_LOCK("+lockExpr+")", lockKey).Scan(&released)
		}, nil
	case dialect.Postgres:
		h := fnv.New64a()
		_, _ = h.Write([]byte("oipivot:schema_init:" + lockKey))
		lockID := int64(h.Sum64())
		if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", lockID); err != nil {
			return nil, fmt.Errorf("申请 PostgreSQL 建表互斥锁 %q 失败: %w", lockKey, err)
		}
		return func() {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = conn.ExecContext(releaseCtx, "SELECT pg_advisory_unlock($1)", lockID)
		}, nil
	default:
		return func() {}, nil
	}
}
