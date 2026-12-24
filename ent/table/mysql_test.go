package table

import (
	"context"
	stdsql "database/sql"
	sqldriver "database/sql/driver"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	entsqlruntime "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"
	"github.com/stretchr/testify/require"
)

func TestMigrateOptionsPreservesExplicitCollationAndDefaults(t *testing.T) {
	explicitBin := &entsql.Annotation{
		Charset:   "utf8mb4",
		Collation: "utf8mb4_0900_bin",
	}
	explicitFalse := false
	explicitNoComment := &entsql.Annotation{
		Collation:    "utf8mb4_unicode_ci",
		WithComments: &explicitFalse,
	}
	tables := []*schema.Table{
		{
			Name:       "explicit_bin_table",
			Annotation: explicitBin,
			Columns: []*schema.Column{
				{Name: "u1", Type: field.TypeUUID},
				{Name: "u2", Type: field.TypeUUID, SchemaType: map[string]string{dialect.MySQL: "binary(16)"}},
			},
		},
		{
			Name: "default_table",
		},
		{
			Name:       "custom_comment_table",
			Annotation: explicitNoComment,
		},
	}

	var captured []*schema.Table
	err := mysqlTableDefaultsHook(schema.CreateFunc(func(_ context.Context, got ...*schema.Table) error {
		captured = got
		return nil
	})).Create(context.Background(), tables...)
	require.NoError(t, err)
	require.Len(t, captured, 3)

	// 1. 显式声明 utf8mb4_0900_bin 的表不得被覆写为 as_cs，且原始指针不被就地污染。
	require.Equal(t, "utf8mb4", captured[0].Annotation.Charset)
	require.Equal(t, "utf8mb4_0900_bin", captured[0].Annotation.Collation)
	require.NotNil(t, captured[0].Annotation.WithComments)
	require.True(t, *captured[0].Annotation.WithComments)
	require.Nil(t, explicitBin.WithComments)
	require.Equal(t, "char(36)", captured[0].Columns[0].SchemaType[dialect.MySQL])
	require.Equal(t, "binary(16)", captured[0].Columns[1].SchemaType[dialect.MySQL])

	// 2. 未声明 Annotation 的表自动填充 utf8mb4 + utf8mb4_0900_as_cs + WithComments=true。
	require.Equal(t, MySQLCharset, captured[1].Annotation.Charset)
	require.Equal(t, MySQLCaseSensitiveCollation, captured[1].Annotation.Collation)
	require.NotNil(t, captured[1].Annotation.WithComments)
	require.True(t, *captured[1].Annotation.WithComments)

	// 3. 显式关闭注释的表保持原配置。
	require.Equal(t, MySQLCharset, captured[2].Annotation.Charset)
	require.Equal(t, "utf8mb4_unicode_ci", captured[2].Annotation.Collation)
	require.NotNil(t, captured[2].Annotation.WithComments)
	require.False(t, *captured[2].Annotation.WithComments)
}

type fakeLockState struct {
	mu      sync.Mutex
	queries []string
	connIDs []int
	nextID  int
}

type fakeLockDriver struct {
	state *fakeLockState
}

func (d *fakeLockDriver) Open(_ string) (sqldriver.Conn, error) {
	d.state.mu.Lock()
	d.state.nextID++
	id := d.state.nextID
	d.state.mu.Unlock()
	return &fakeLockConn{state: d.state, id: id}, nil
}

type fakeLockConn struct {
	state *fakeLockState
	id    int
}

func (c *fakeLockConn) Prepare(query string) (sqldriver.Stmt, error) {
	return &fakeLockStmt{conn: c, query: query}, nil
}
func (c *fakeLockConn) Close() error                 { return nil }
func (c *fakeLockConn) Begin() (sqldriver.Tx, error) { return fakeLockTx{}, nil }

type fakeLockTx struct{}

func (fakeLockTx) Commit() error   { return nil }
func (fakeLockTx) Rollback() error { return nil }

type fakeLockStmt struct {
	conn  *fakeLockConn
	query string
}

func (s *fakeLockStmt) Close() error  { return nil }
func (s *fakeLockStmt) NumInput() int { return -1 }
func (s *fakeLockStmt) Exec(_ []sqldriver.Value) (sqldriver.Result, error) {
	s.conn.state.mu.Lock()
	s.conn.state.queries = append(s.conn.state.queries, s.query)
	s.conn.state.connIDs = append(s.conn.state.connIDs, s.conn.id)
	s.conn.state.mu.Unlock()
	return sqldriver.RowsAffected(1), nil
}
func (s *fakeLockStmt) Query(_ []sqldriver.Value) (sqldriver.Rows, error) {
	s.conn.state.mu.Lock()
	s.conn.state.queries = append(s.conn.state.queries, s.query)
	s.conn.state.connIDs = append(s.conn.state.connIDs, s.conn.id)
	s.conn.state.mu.Unlock()
	return &fakeOneIntRow{val: 1}, nil
}

type fakeOneIntRow struct {
	val  int64
	read bool
}

func (r *fakeOneIntRow) Columns() []string { return []string{"locked"} }
func (r *fakeOneIntRow) Close() error      { return nil }
func (r *fakeOneIntRow) Next(dest []sqldriver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0] = r.val
	return nil
}

func TestRunExclusiveSchemaInitSingleConnUnderMaxOpenConnsOne(t *testing.T) {
	state := &fakeLockState{}
	driverName := "fake_mysql_lock_test"
	stdsql.Register(driverName, &fakeLockDriver{state: state})

	db, err := stdsql.Open(driverName, "dsn")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	entDrv := entsqlruntime.OpenDB(dialect.MySQL, db)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	err = RunExclusiveSchemaInit(ctx, entDrv, "base-knowledge", func(innerCtx context.Context, pinned dialect.Driver) error {
		// 验证在同一连接上执行普通 DDL 与事务均不会触发 maxOpenConns=1 死锁。
		if err := pinned.Exec(innerCtx, "CREATE TABLE IF NOT EXISTS demo (id INT PRIMARY KEY)", []any{}, nil); err != nil {
			return err
		}
		tx, err := pinned.Tx(innerCtx)
		if err != nil {
			return err
		}
		if err := tx.Exec(innerCtx, "CREATE INDEX idx_demo ON demo (id)", []any{}, nil); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	})
	require.NoError(t, err)

	state.mu.Lock()
	defer state.mu.Unlock()
	require.Len(t, state.queries, 4)
	require.True(t, strings.Contains(state.queries[0], "GET_LOCK"))
	require.True(t, strings.Contains(state.queries[1], "CREATE TABLE"))
	require.True(t, strings.Contains(state.queries[2], "CREATE INDEX"))
	require.True(t, strings.Contains(state.queries[3], "RELEASE_LOCK"))
	// 全部 4 条语句必须运行在同一物理连接上。
	for _, cid := range state.connIDs {
		require.Equal(t, 1, cid)
	}
}
