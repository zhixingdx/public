package audit

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	km "github.com/go-kratos/kratos/v3/metadata"
	_ "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
	public "github.com/zhixingdx/public/api/base/audit/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/workflow/polling"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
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
	takeover := time.Now().Add(time.Hour).UnixMilli()
	restored := make(chan *public.ArchiveRestoreItem, 4)
	srv := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		if len(md.Get("authorization")) > 0 || len(md.Get("x-md-global-staffid")) > 0 {
			return nil, status.Error(codes.PermissionDenied, "unexpected parent identity")
		}
		reply, err := handle(ctx, req)
		switch v := req.(type) {
		case *public.ConfirmArchiveRestoreRequest:
			restored <- v.Items[0]
		case *public.ConfirmSoftDeleteRequest:
			if err == nil && v.RecordIDs[0] == "1000/stale" {
				// 模拟服务端已接单，本地回执落库前由另一轮领取。
				_, err = db.ExecContext(ctx, "UPDATE audit_delete_confirmations SET next_attempt_at=? WHERE record_id=?", takeover, v.RecordIDs[0])
			}
		}
		return reply, err
	}))
	fixture := &confirmationFixture{delivered: map[string]int{}}
	public.RegisterBaseAuditPortalPlusServer(srv, fixture)
	public.RegisterBaseAuditManagePlusServer(srv, &confirmationManageFixture{fixture: fixture})
	go srv.Serve(conn)
	t.Cleanup(srv.Stop)

	config := testProducerConfig(t, conn.Addr().String(), ProducerConfig{UnscopedTenant: "platform"})
	first, err := NewRuntime(config, "base-example", nil)
	require.NoError(t, err)
	t.Cleanup(first.Close)
	items := make([]PreparedRecord, 0, 3)
	for _, name := range []string{"rolled-back", "crash", "lost-reply"} {
		record := first.Record(ctx, DataPolicy{Service: "base-example", ActionPrefix: "example.item"}, name, "soft_delete.prepare")
		record.Snapshot = `{"id":"` + name + `"}`
		if name == "crash" {
			record.Snapshot = fmt.Sprintf(`{"id":"crash","note":"%s"}`, strings.Repeat("o", inlineSnapshotLimit))
		}
		prepared, err := first.PrepareSoftDelete(ctx, []TenantRecord{{TenantID: "platform", Record: record}})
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
	// 兼容入口只验表与绑定，未收到计划调用时不能从任一副本自行扫描。
	legacy, err := NewRuntime(config, "base-example", nil)
	require.NoError(t, err)
	t.Cleanup(legacy.Close)
	require.NoError(t, legacy.StartConfirmationOutbox(store))
	require.Never(t, func() bool {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		return fixture.delivered[items[1].RecordID] != 0
	}, 300*time.Millisecond, 25*time.Millisecond)
	replica, err := NewRuntime(config, "base-example", nil)
	require.NoError(t, err)
	t.Cleanup(replica.Close)
	deployment := items[1].SourceDeploymentID
	require.False(t, replica.ConfirmationOutboxBound("base-example", deployment))
	require.NoError(t, replica.BindConfirmationOutbox(store))
	require.True(t, replica.ConfirmationOutboxBound("base-example", deployment))
	require.True(t, legacy.ConfirmationOutboxBound("base-example", deployment))

	require.False(t, replica.ConfirmationOutboxBound("other", deployment))
	require.False(t, replica.ConfirmationOutboxBound("base-example", "other"))
	// 旧版恢复表没有请求头和管理面标记，重放仍须从行内还原原执行人和目标。
	confirmation := replica.NewPreparedRestore(meta.SetStaffID(ctx, "operator"), "1000", "base-example", "1000/old", "restored")
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, SaveRecoveryAndEnqueueConfirm(ctx, mysqlConfirmationStore{tx}, "1000", "1000/old", "resource", "restored", confirmation))
	require.NoError(t, tx.Commit())
	_, err = db.ExecContext(ctx, "UPDATE audit_restore_confirmations SET next_attempt_at=0")
	require.NoError(t, err)
	parent := meta.SetStaffID(meta.ForceInjectTenantID(ctx, "other"), "other-staff")
	parent = km.AppendToClientContext(parent, "x-md-global-staffid", "wrong")
	parent = metadata.AppendToOutgoingContext(parent, "authorization", "wrong")
	// 让两个副本先读到同一批待办，再并发领取，验证跨版本入口和数据库 CAS。
	options := polling.Options{BatchSize: 40, Concurrency: 4, PerTenant: 2, ItemTimeout: 2 * time.Second}
	var sources []polling.Source[Confirmation]
	for _, runtime := range []*Runtime{legacy, replica} {
		source := runtime.ConfirmationSource()
		page, err := source.List(ctx, options.BatchSize)
		require.NoError(t, err)
		require.Len(t, page, 3)
		require.ErrorIs(t, source.Process(parent, page[0].Value), ErrUnavailable)
		source.List = func(context.Context, int) ([]polling.Item[Confirmation], error) { return page, nil }
		sources = append(sources, source)
	}
	done := make(chan error, len(sources))
	for _, source := range sources {
		go func() {
			_, err := polling.Run(parent, options, source)
			done <- err
		}()
	}
	for range sources {
		require.NoError(t, <-done)
	}
	require.Len(t, restored, 1)
	item := <-restored
	require.Equal(t, "operator", item.ActorID)
	require.Equal(t, "staff", item.ActorType)
	require.Equal(t, "restored", item.RestoredBizID)
	recovered, err := ReadRecovery(ctx, store, "1000", "1000/old", "resource")
	require.NoError(t, err)
	require.Equal(t, "restored", recovered)
	var body string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT content FROM audit_archive_bodies WHERE record_id=? AND tenant_id=? AND source_deployment_id=?", items[1].RecordID, "platform", deployment).Scan(&body))
	require.Greater(t, len(body), inlineSnapshotLimit)
	require.Equal(t, items[1].archiveBody, body)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM audit_delete_confirmations)+(SELECT COUNT(*) FROM audit_restore_confirmations)").Scan(&count))
	require.Zero(t, count)
	fixture.mu.Lock()
	require.Zero(t, fixture.delivered[items[0].RecordID])
	require.Equal(t, 1, fixture.delivered[items[1].RecordID])
	require.Equal(t, lostDeliveries+1, fixture.delivered[items[2].RecordID])
	fixture.mu.Unlock()

	source := replica.ConfirmationSource()
	put := func(id, tenant, service, origin string, due int64) {
		t.Helper()
		_, err := db.ExecContext(ctx, "INSERT INTO audit_delete_confirmations (record_id,tenant_id,source_service,source_deployment_id,next_attempt_at) VALUES (?,?,?,?,?)", id, tenant, service, origin, due)
		require.NoError(t, err)
	}
	put("1000/stale", "1000", "base-example", deployment, 0)
	put("1000/foreign", "1000", "other-service", deployment, 0)
	put("1000/other-db", "1000", "base-example", deployment+"-other", 0)
	stats, err := polling.Run(parent, options, source)
	require.ErrorIs(t, err, polling.ErrItems)
	require.Equal(t, 1, stats.Failed)
	var due int64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT next_attempt_at FROM audit_delete_confirmations WHERE record_id='1000/stale'").Scan(&due))
	require.Equal(t, takeover, due)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_delete_confirmations WHERE attempts=0").Scan(&count))
	require.Equal(t, 2, count)
	stats, err = polling.Run(parent, options, source)
	require.NoError(t, err)
	require.Zero(t, stats)
	t.Log("原表双副本领取、丢回执、恢复原经办人、正文保留、异部署和失租写回均已验证")

	// 旧库的系统租户占满整页时，下一轮须能推进正常租户，异常项不能被确认或改写归属。
	for i := range 20 {
		put(fmt.Sprintf("invalid/%02d", i), fmt.Sprintf("r:%02d", i), "base-example", deployment, 0)
	}
	put("valid/one", "valid", "base-example", deployment, 1)
	stats, err = polling.Run(parent, options, source)
	require.ErrorIs(t, err, polling.ErrItems)
	require.Equal(t, 20, stats.Failed)
	stats, err = polling.Run(parent, options, source)
	require.NoError(t, err)
	require.Equal(t, 1, stats.Completed)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_delete_confirmations WHERE tenant_id LIKE 'r:%' AND next_attempt_at>? AND attempts=0", time.Now().UnixMilli()).Scan(&count))
	require.Equal(t, 20, count)

	for i := range 23 {
		put(fmt.Sprintf("large/%02d", i), "large", "base-example", deployment, 0)
	}
	put("small/one", "small", "base-example", deployment, 1)
	page, err := source.List(ctx, options.BatchSize)
	require.NoError(t, err)
	require.Len(t, page, 20)
	require.Equal(t, "small", page[1].TenantID)
	// 原版领取只比对 record_id 和 next_attempt_at。已被旧实例领取的项不能由新版再次派发。
	_, err = db.ExecContext(ctx, "UPDATE audit_delete_confirmations SET next_attempt_at=?, attempts=1 WHERE record_id=? AND next_attempt_at=0", takeover, page[0].Value.record.RecordID)
	require.NoError(t, err)
	tenantCtx, err := polling.TenantContext(ctx, "large", meta.DefaultRealm)
	require.NoError(t, err)
	require.NoError(t, source.Process(tenantCtx, page[0].Value))
	fixture.mu.Lock()
	require.Zero(t, fixture.delivered[page[0].Value.record.RecordID])
	fixture.mu.Unlock()

	fixture.dropReply.Store(true)
	stats, err = polling.Run(ctx, options, source)
	require.ErrorIs(t, err, polling.ErrItems)
	require.Equal(t, 20, stats.Failed)
	fixture.dropReply.Store(false)
	stats, err = polling.Run(ctx, options, source)
	require.NoError(t, err)
	require.Equal(t, 3, stats.Completed)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_delete_confirmations WHERE attempts=1 AND next_attempt_at>0 AND next_attempt_at<?", takeover).Scan(&count))
	require.Equal(t, 20, count)
	replica.Close()
	require.False(t, replica.ConfirmationOutboxBound("base-example", deployment))
	_, err = source.List(ctx, options.BatchSize)
	require.ErrorIs(t, err, ErrUnavailable)
}

func TestConfirmationSourceRequiresBoundRuntime(t *testing.T) {
	for _, runtime := range []*Runtime{nil, {}} {
		require.False(t, runtime.ConfirmationOutboxBound("base-example", "deployment"))
		require.ErrorIs(t, runtime.BindConfirmationOutbox(nil), ErrUnavailable)
		source := runtime.ConfirmationSource()
		_, err := source.List(t.Context(), 40)
		require.ErrorIs(t, err, ErrUnavailable)
		require.ErrorIs(t, source.Process(t.Context(), Confirmation{}), ErrUnavailable)
	}
}
