package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

const checkpointTable = "search_checkpoints"

// ErrCheckpointConflict 表示同一范围已有其他轮次提交或索引已换代，必须重新读取进度并回源同步。
var ErrCheckpointConflict = errors.New("搜索同步检查点版本已变化")

// CheckpointDB 由服务自己的 Ent 客户端提供，在当前业务库保存搜索同步进度。
type CheckpointDB interface {
	// ExecContext 在当前连接执行建表或按版本更新进度的语句。
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	// QueryContext 在同一业务库读取检查点，行集由调用方关闭。
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Checkpoint 是一次同步读取的进度快照，提交后不能复用。
type Checkpoint struct {
	// Through 为本代次同范围上一次整轮成功的 UTC 上界，零值表示需要全量初始化。
	Through time.Time
	// Reconciled 为本代次同范围最近一次完整对账的 UTC 上界，零值表示尚未对账。
	Reconciled time.Time

	db         CheckpointDB
	driver     string
	index      string
	scope      string
	generation string
	revision   int64
}

// checkpointDriver 和服务建立 Ent 连接时采用相同的默认值及方言限制。
func checkpointDriver(driver string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "", dialect.MySQL:
		return dialect.MySQL, nil
	case dialect.Postgres:
		return dialect.Postgres, nil
	default:
		return "", errors.New("不支持的搜索同步检查点数据库驱动")
	}
}

// CreateCheckpointTable 在服务建表锁的专用连接上初始化内部进度表。
func CreateCheckpointTable(ctx context.Context, db CheckpointDB, driver string) error {
	if db == nil {
		return errors.New("创建搜索同步检查点表需要数据库")
	}
	driver, err := checkpointDriver(driver)
	if err != nil {
		return err
	}
	// 用可空的 Unix 秒区分未完成和纪元时刻，避免会话时区改变同步上界。
	ddl := `CREATE TABLE IF NOT EXISTS search_checkpoints (
 index_name VARCHAR(255) NOT NULL, scope_hash CHAR(64) NOT NULL,
 generation VARCHAR(255) NOT NULL, revision BIGINT NOT NULL,
 through_sec BIGINT NULL, reconciled_sec BIGINT NULL,
 PRIMARY KEY (index_name, scope_hash))`
	if driver == dialect.MySQL {
		ddl += " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"
	}
	_, err = db.ExecContext(ctx, ddl)
	return err
}

// checkpointScope 按原始租户 ID 排序去重，拒绝空 ID，避免子集和不限范围共用进度。
func checkpointScope(tenants []string) (string, error) {
	ids := slices.Clone(tenants)
	for _, id := range ids {
		if id == "" || strings.TrimSpace(id) != id || strings.ContainsRune(id, '\x00') {
			return "", errors.New("搜索同步的租户标识无效")
		}
	}
	slices.Sort(ids)
	// 标识内禁止 NUL，因此拼接保留集合边界。空切片和 nil 都表示全部租户。
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(slices.Compact(ids), "\x00")))), nil
}

// LoadCheckpoint 在持有索引写锁时读取进度。index 须含服务和环境前缀，generation 为物理索引 UUID。
// 首次使用或索引换代时先登记空进度，旧轮次此后无法再向该范围提交。
func LoadCheckpoint(ctx context.Context, db CheckpointDB, driver, index, generation string, tenants []string) (Checkpoint, error) {
	if db == nil || strings.TrimSpace(index) == "" || strings.TrimSpace(generation) == "" || len(index) > 255 || len(generation) > 255 {
		return Checkpoint{}, errors.New("搜索同步需要数据库、索引和物理索引代次")
	}
	driver, err := checkpointDriver(driver)
	if err != nil {
		return Checkpoint{}, err
	}
	scope, err := checkpointScope(tenants)
	if err != nil {
		return Checkpoint{}, err
	}
	p := Checkpoint{db: db, driver: driver, index: index, scope: scope}
	if err := p.read(ctx); err != nil {
		return Checkpoint{}, fmt.Errorf("读取搜索同步检查点失败: %w", err)
	}
	builder := entsql.Dialect(driver)
	switch {
	case p.revision == 0:
		// 并发初始化由主键裁决，失败的轮次需从头读取，不能覆盖其他副本的进度。
		q, args := builder.Insert(checkpointTable).Columns("index_name", "scope_hash", "generation", "revision").
			Values(index, scope, generation, 1).Query()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			return Checkpoint{}, fmt.Errorf("初始化搜索同步检查点失败: %w", err)
		}
	case p.generation == generation:
		return p, nil
	default:
		// 即使别名切回曾经使用过的 UUID，版本也继续递增，防止旧任务迟到提交。
		update := builder.Update(checkpointTable).Set("generation", generation).SetNull("through_sec").SetNull("reconciled_sec")
		if err := p.update(ctx, update); err != nil {
			return Checkpoint{}, fmt.Errorf("切换搜索同步检查点代次失败: %w", err)
		}
	}
	p.generation, p.revision = generation, p.revision+1
	p.Through, p.Reconciled = time.Time{}, time.Time{}
	return p, nil
}

// key 始终以同一范围读取并更新，避免单租户同步推进全部租户的进度。
func (p Checkpoint) key() *entsql.Predicate {
	return entsql.And(entsql.EQ("index_name", p.index), entsql.EQ("scope_hash", p.scope))
}

// read 回读进度并在任何后续写入前归还连接，revision 为零表示尚未建立该范围。
func (p *Checkpoint) read(ctx context.Context) (err error) {
	q, args := entsql.Dialect(p.driver).Select("generation", "revision", "through_sec", "reconciled_sec").
		From(entsql.Table(checkpointTable)).Where(p.key()).Query()
	rows, err := p.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var through, reconciled sql.NullInt64
		if err := rows.Scan(&p.generation, &p.revision, &through, &reconciled); err != nil {
			return err
		}
		if through.Valid {
			p.Through = time.Unix(through.Int64, 0).UTC()
		}
		if reconciled.Valid {
			p.Reconciled = time.Unix(reconciled.Int64, 0).UTC()
		}
	}
	return rows.Err()
}

// Commit 用绑定写锁的上下文提交整轮成功的秒级上界，仅完整对账后才推进 Reconciled。
func (p Checkpoint) Commit(ctx context.Context, until time.Time, reconciled bool) error {
	if p.db == nil || until.IsZero() || until.Nanosecond() != 0 || until.Before(p.Through) {
		return errors.New("搜索同步检查点缺失或提交上界无效")
	}
	update := entsql.Dialect(p.driver).Update(checkpointTable).Set("through_sec", until.Unix())
	if reconciled {
		update.Set("reconciled_sec", until.Unix())
	}
	return p.update(ctx, update)
}

// update 按读取时的索引代次和版本修改单行，即使同秒重扫也必须递增版本。
func (p Checkpoint) update(ctx context.Context, update *entsql.UpdateBuilder) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q, args := update.Set("revision", p.revision+1).Where(entsql.And(
		p.key(), entsql.EQ("generation", p.generation), entsql.EQ("revision", p.revision),
	)).Query()
	result, err := p.db.ExecContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("更新搜索同步检查点失败: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("核对搜索同步检查点更新行数失败: %w", err)
	}
	if n != 1 {
		return ErrCheckpointConflict
	}
	return nil
}
