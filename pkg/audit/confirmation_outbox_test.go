package audit

import (
	"context"
	"database/sql"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	public "github.com/zhixingdx/public/api/base/audit/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type mysqlConfirmationStore struct {
	sqlExecutor
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (mysqlConfirmationStore) AuditDialect() string { return "mysql" }

type confirmationFixture struct {
	producerTestService
	dropReply atomic.Bool
	mu        sync.Mutex
	delivered map[string]int
}

type confirmationManageFixture struct {
	public.UnimplementedBaseAuditManagePlusServer
	fixture *confirmationFixture
}

func (m *confirmationManageFixture) AppendRecords(ctx context.Context, req *public.ManageAppendRecordsRequest) (*public.AppendRecordsReply, error) {
	return (&producerTestManageService{base: &m.fixture.producerTestService}).AppendRecords(ctx, req)
}

func (m *confirmationManageFixture) ConfirmSoftDelete(ctx context.Context, req *public.ManageConfirmSoftDeleteRequest) (*public.AppendRecordsReply, error) {
	reply, err := (&producerTestManageService{base: &m.fixture.producerTestService}).ConfirmSoftDelete(ctx, req)
	if err != nil {
		return nil, err
	}
	m.fixture.mu.Lock()
	for i, id := range req.RecordIDs {
		if m.fixture.delivered[id] > 0 {
			reply.Data[i].Status = "duplicate"
		}
		m.fixture.delivered[id]++
	}
	m.fixture.mu.Unlock()
	if m.fixture.dropReply.Load() {
		return nil, status.Error(codes.Unavailable, "fixture dropped committed receipt")
	}
	return reply, nil
}

func (s *confirmationFixture) ConfirmSoftDelete(ctx context.Context, req *public.ConfirmSoftDeleteRequest) (*public.AppendRecordsReply, error) {
	reply, err := s.producerTestService.ConfirmSoftDelete(ctx, req)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	for i, id := range req.RecordIDs {
		if s.delivered[id] > 0 {
			reply.Data[i].Status = "duplicate"
		}
		s.delivered[id]++
	}
	s.mu.Unlock()
	if s.dropReply.Load() {
		return nil, status.Error(codes.Unavailable, "fixture dropped committed receipt")
	}
	return reply, nil
}

func TestDeleteConfirmationOutboxMySQL(t *testing.T) {
	dsn := os.Getenv("OIPIVOT_AUDIT_OUTBOX_TEST_DSN")
	if dsn == "" {
		t.Skip("需独立的 MySQL 删除确认测试库")
	}
	ctx := t.Context()
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	store := mysqlConfirmationStore{db}
	require.NoError(t, CreateConfirmationOutbox(ctx, store))
	_, err = db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS confirmation_fixture (id VARCHAR(100) PRIMARY KEY)")
	require.NoError(t, err)

	conn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	fixture := &confirmationFixture{delivered: map[string]int{}}
	public.RegisterBaseAuditPortalPlusServer(srv, fixture)
	public.RegisterBaseAuditManagePlusServer(srv, &confirmationManageFixture{fixture: fixture})
	go srv.Serve(conn)
	t.Cleanup(srv.Stop)

	config := testProducerConfig(t, conn.Addr().String(), ProducerConfig{UnscopedTenant: "alpha"})
	first, err := NewRuntime(config, "base-example", nil)
	require.NoError(t, err)
	t.Cleanup(first.Close)
	items := make([]PreparedRecord, 0, 3)
	for _, name := range []string{"rolled-back", "crash", "lost-reply"} {
		record := first.Record(ctx, DataPolicy{Service: "base-example", ActionPrefix: "example.item"}, name, "soft_delete.prepare")
		record.Snapshot = `{"id":"` + name + `"}`
		prepared, err := first.PrepareSoftDelete(ctx, []TenantRecord{{TenantID: "alpha", Record: record}})
		require.NoError(t, err)
		require.Len(t, prepared, 1)
		items = append(items, prepared[0])
	}

	for i, item := range items {
		_, err = db.ExecContext(ctx, "INSERT INTO confirmation_fixture (id) VALUES (?)", item.RecordID)
		require.NoError(t, err)
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, "DELETE FROM confirmation_fixture WHERE id = ?", item.RecordID)
		require.NoError(t, err)
		require.NoError(t, EnqueueDeleteConfirmations(ctx, mysqlConfirmationStore{tx}, []PreparedRecord{item}))
		if i == 0 {
			require.NoError(t, tx.Rollback())
		} else {
			require.NoError(t, tx.Commit())
		}
	}
	// 第一笔提交后直接退出而不发送；另一笔中央收到确认，但响应丢失。
	fixture.dropReply.Store(true)
	first.ConfirmCommittedSoftDelete(store, items[2:])
	require.Zero(t, first.Dropped())
	first.Close()
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM confirmation_fixture").Scan(&count))
	require.Equal(t, 1, count)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_delete_confirmations").Scan(&count))
	require.Equal(t, 2, count)
	fixture.mu.Lock()
	lostDeliveries := fixture.delivered[items[2].RecordID]
	fixture.mu.Unlock()
	require.Positive(t, lostDeliveries)

	fixture.dropReply.Store(false)
	_, err = db.ExecContext(ctx, "UPDATE audit_delete_confirmations SET next_attempt_at = 0")
	require.NoError(t, err)
	for range 2 {
		replica, err := NewRuntime(config, "base-example", nil)
		require.NoError(t, err)
		t.Cleanup(replica.Close)
		require.NoError(t, replica.StartConfirmationOutbox(store))
	}
	require.Eventually(t, func() bool {
		var waiting int
		err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_delete_confirmations").Scan(&waiting)
		return err == nil && waiting == 0
	}, 6*time.Second, 25*time.Millisecond)
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	require.Zero(t, fixture.delivered[items[0].RecordID])
	require.Equal(t, 1, fixture.delivered[items[1].RecordID])
	require.Equal(t, lostDeliveries+1, fixture.delivered[items[2].RecordID])
}
