package audit

import (
	"context"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/workflow/polling"
)

const (
	confirmationTable        = "audit_delete_confirmations"
	restoreConfirmationTable = "audit_restore_confirmations"
)

const confirmationDDL = `CREATE TABLE IF NOT EXISTS audit_delete_confirmations (
 record_id VARCHAR(128) NOT NULL PRIMARY KEY,
 tenant_id VARCHAR(63) NOT NULL,
 manage_plane BOOLEAN NOT NULL,
 source_service VARCHAR(128) NOT NULL,
 source_deployment_id VARCHAR(128) NOT NULL,
 next_attempt_at BIGINT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0`

const restoreConfirmationDDL = `CREATE TABLE IF NOT EXISTS audit_restore_confirmations (
 record_id VARCHAR(128) NOT NULL PRIMARY KEY,
 tenant_id VARCHAR(63) NOT NULL,
 manage_plane BOOLEAN NOT NULL,
 source_service VARCHAR(128) NOT NULL,
 source_deployment_id VARCHAR(128) NOT NULL,
 restored_biz_id VARCHAR(128) NOT NULL,
 actor_id VARCHAR(128) NOT NULL,
 actor_type VARCHAR(63) NOT NULL,
 next_attempt_at BIGINT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0`

const (
	confirmationIndex        = "audit_delete_confirmations_due"
	restoreConfirmationIndex = "audit_restore_confirmations_due"
)

// CreateConfirmationOutbox 支持由迁移身份初始化的自动建表模式，统一创建删除确认、归档恢复幂等及恢复确认表。
func CreateConfirmationOutbox(ctx context.Context, db RecoveryStore) error {
	if err := createOutboxTable(ctx, db, confirmationTable, confirmationDDL, confirmationIndex); err != nil {
		return err
	}
	if err := createOutboxTable(ctx, db, restoreConfirmationTable, restoreConfirmationDDL, restoreConfirmationIndex); err != nil {
		return err
	}
	recovery := RecoveryDDL
	if db.AuditDialect() == dialect.MySQL {
		recovery += " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"
	}
	if _, err := db.ExecContext(ctx, recovery); err != nil {
		return err
	}
	return createArchiveBodyStore(ctx, db)
}

func createOutboxTable(ctx context.Context, db RecoveryStore, table, baseDDL, indexName string) error {
	statement := baseDDL
	if db.AuditDialect() == dialect.MySQL {
		statement += ", KEY " + indexName + " (source_deployment_id, next_attempt_at, record_id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"
	} else {
		statement += ")"
	}
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return err
	}
	if db.AuditDialect() == dialect.Postgres {
		_, err := db.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS "+indexName+" ON "+table+" (source_deployment_id, next_attempt_at, record_id)")
		return err
	}
	return nil
}

// confirmableTenant 与后台实际执行入口共用租户规则，拒绝无法补投的系统域。
func confirmableTenant(ctx context.Context, tenant string) bool {
	_, err := polling.TenantContext(ctx, tenant, meta.DefaultRealm)
	return err == nil
}

// EnqueueDeleteConfirmations 必须与删除使用同一源库事务。提交前发生的所有失败都会撤销待办。
func EnqueueDeleteConfirmations(ctx context.Context, tx RecoveryStore, prepared []PreparedRecord) error {
	next := time.Now().Add(5 * time.Second).UnixMilli()
	for offset := 0; offset < len(prepared); offset += confirmMaxRecordIDs {
		builder := sql.Dialect(tx.AuditDialect()).Insert(confirmationTable).
			Columns("record_id", "tenant_id", "manage_plane", "source_service", "source_deployment_id", "next_attempt_at")
		for _, item := range prepared[offset:min(offset+confirmMaxRecordIDs, len(prepared))] {
			if !confirmableTenant(ctx, item.TenantID) {
				return ErrProjection
			}
			if item.archiveBody != "" {
				statement, args := sql.Dialect(tx.AuditDialect()).Insert(largeSnapshotTable).Columns("tenant_id", "source_deployment_id", "record_id", "content").Values(item.TenantID, item.SourceDeploymentID, item.RecordID, item.archiveBody).Query()
				if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
					return err
				}
			}
			builder.Values(item.RecordID, item.TenantID, item.ManagePlane, item.SourceService, item.SourceDeploymentID, next)
		}
		query, args := builder.Query()
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

// EnqueueRestoreConfirmations 必须与归档恢复写入使用同一源库事务。
func EnqueueRestoreConfirmations(ctx context.Context, tx RecoveryStore, prepared []PreparedRestore) error {
	next := time.Now().Add(5 * time.Second).UnixMilli()
	for offset := 0; offset < len(prepared); offset += confirmMaxRecordIDs {
		builder := sql.Dialect(tx.AuditDialect()).Insert(restoreConfirmationTable).
			Columns("record_id", "tenant_id", "manage_plane", "source_service", "source_deployment_id", "restored_biz_id", "actor_id", "actor_type", "next_attempt_at")
		for _, item := range prepared[offset:min(offset+confirmMaxRecordIDs, len(prepared))] {
			if !confirmableTenant(ctx, item.TenantID) {
				return ErrProjection
			}
			builder.Values(item.RecordID, item.TenantID, item.ManagePlane, item.SourceService, item.SourceDeploymentID, item.RestoredBizID, item.ActorID, item.ActorType, next)
		}
		query, args := builder.Query()
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

// ConfirmCommittedSoftDelete 尽快确认请求已提交的删除。失败或响应丢失时，待办由后台继续重放。
func (r *Runtime) ConfirmCommittedSoftDelete(db RecoveryStore, prepared []PreparedRecord) {
	if r == nil || len(prepared) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r.confirmQueuedDeletes(ctx, db, prepared)
}

// ConfirmCommittedArchiveRestore 尽快确认请求已提交的归档恢复。失败或响应丢失时，待办由后台继续重放。
func (r *Runtime) ConfirmCommittedArchiveRestore(db RecoveryStore, prepared []PreparedRestore) {
	if r == nil || len(prepared) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r.confirmQueuedRestores(ctx, db, prepared)
}

func (r *Runtime) confirmQueuedDeletes(ctx context.Context, db RecoveryStore, prepared []PreparedRecord) {
	r.confirmSoftDelete(ctx, prepared, func(ctx context.Context, confirmed []PreparedRecord) {
		ids := make([]any, 0, len(confirmed))
		for _, item := range confirmed {
			ids = append(ids, item.RecordID)
		}
		first := confirmed[0]
		query, args := sql.Dialect(db.AuditDialect()).Delete(confirmationTable).
			Where(immediateConfirmation(first.TenantID, first.SourceService, first.SourceDeploymentID, first.ManagePlane, ids)).Query()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			r.logDiagnostic("confirm_outbox_ack")
		}
	})
}

func (r *Runtime) confirmQueuedRestores(ctx context.Context, db RecoveryStore, prepared []PreparedRestore) {
	r.confirmArchiveRestore(ctx, prepared, func(ctx context.Context, confirmed []PreparedRestore) {
		ids := make([]any, 0, len(confirmed))
		for _, item := range confirmed {
			ids = append(ids, item.RecordID)
		}
		first := confirmed[0]
		query, args := sql.Dialect(db.AuditDialect()).Delete(restoreConfirmationTable).
			Where(immediateConfirmation(first.TenantID, first.SourceService, first.SourceDeploymentID, first.ManagePlane, ids)).Query()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			r.logDiagnostic("confirm_restore_outbox_ack")
		}
	})
}

// 同步回执只清理由本次事务登记且尚未被后台领取的行。
func immediateConfirmation(tenant, service, deployment string, manage bool, ids []any) *sql.Predicate {
	return sql.And(sql.EQ("tenant_id", tenant), sql.EQ("manage_plane", manage), sql.EQ("source_service", service),
		sql.EQ("source_deployment_id", deployment), sql.In("record_id", ids...), sql.EQ("attempts", 0))
}

// BindConfirmationOutbox 验证源库结构，保留大快照回读和确认所需的原始数据源。
func (r *Runtime) BindConfirmationOutbox(db RecoveryStore) error {
	if r == nil || r.producer == nil || db == nil {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, spec := range []struct {
		table   string
		columns []string
	}{
		{largeSnapshotTable, []string{"tenant_id", "source_deployment_id", "record_id", "content"}},
		{confirmationTable, confirmationColumns(false)},
		{restoreConfirmationTable, confirmationColumns(true)},
	} {
		query, args := sql.Dialect(db.AuditDialect()).
			Select(spec.columns...).
			From(sql.Table(spec.table)).Where(sql.EQ("record_id", "")).Query()
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return ErrUnavailable
	}
	if r.archiveStore == nil {
		r.archiveStore = db
	}
	return nil
}

// ConfirmationOutboxBound 供服务在启动确认 Worker 前核对源库接线。
func (r *Runtime) ConfirmationOutboxBound(service, deployment string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.closed && r.archiveStore != nil && r.producer != nil &&
		r.sourceService == service && r.producer.SourceDeploymentID == deployment
}

// Confirmation 仅存在于一次 Activity 内。恢复目标和原操作者不能写入 Temporal 历史。
type Confirmation struct {
	record   PreparedRestore
	restore  bool
	next     int64
	attempts int
}

func (c Confirmation) table() string {
	if c.restore {
		return restoreConfirmationTable
	}
	return confirmationTable
}

// ConfirmationSource 使用源表既有到期列作为领取版本，与其他副本互斥。
func (r *Runtime) ConfirmationSource() polling.Source[Confirmation] {
	return polling.Source[Confirmation]{List: r.listConfirmations, Process: r.processConfirmation}
}

// 关闭时先拒绝新领取，再排空已经取得源库的有界查询与回执写入。
func (r *Runtime) acquireConfirmationStore() (RecoveryStore, error) {
	if r == nil {
		return nil, ErrUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.archiveStore == nil {
		return nil, ErrUnavailable
	}
	r.wg.Add(1)
	return r.archiveStore, nil
}

func (r *Runtime) listConfirmations(ctx context.Context, limit int) ([]polling.Item[Confirmation], error) {
	if limit < 2 {
		return nil, polling.ErrOptions
	}
	db, err := r.acquireConfirmationStore()
	if err != nil {
		return nil, err
	}
	defer r.wg.Done()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	now := time.Now().UnixMilli()
	var items []polling.Item[Confirmation]
	// 两类各保留一半名额，同一快照的删除和恢复使用不同去重键。
	for _, restore := range []bool{false, true} {
		page, err := r.confirmationPage(ctx, db, now, restore, min(20, limit/2))
		if err != nil {
			r.logDiagnostic("confirm_outbox_query")
			return nil, err
		}
		if err := r.deferInvalidConfirmations(ctx, db, page); err != nil {
			return nil, err
		}
		items = append(items, page...)
	}
	return items, nil
}

// 读取系统域或损坏的行时。保留原归属并按原版本推迟复查，避免永久挤占整页。
// 仍将异常项交给轮询器记为失败，绝不借用其他租户投递。
func (r *Runtime) deferInvalidConfirmations(ctx context.Context, db RecoveryStore, page []polling.Item[Confirmation]) error {
	var invalid []*sql.Predicate
	for i, item := range page {
		_, err := polling.TenantContext(ctx, item.TenantID, item.Realm)
		if err != nil || item.Value.record.RecordID == "" || len(item.Key) > 256 || item.Value.attempts < 0 {
			page[i].Key = ""
			invalid = append(invalid, item.Value.binding())
		}
	}
	if len(invalid) == 0 {
		return nil
	}
	r.logDiagnostic("confirm_outbox_invalid")
	query, args := sql.Dialect(db.AuditDialect()).Update(page[0].Value.table()).
		Set("next_attempt_at", time.Now().Add(5*time.Minute).UnixMilli()).Where(sql.Or(invalid...)).Query()
	_, err := db.ExecContext(ctx, query, args...)
	return err
}

func confirmationColumns(restore bool) []string {
	columns := []string{"record_id", "tenant_id", "manage_plane", "source_service", "source_deployment_id", "next_attempt_at", "attempts"}
	if restore {
		columns = append(columns, "restored_biz_id", "actor_id", "actor_type")
	}
	return columns
}

func (r *Runtime) confirmationPage(ctx context.Context, db RecoveryStore, now int64, restore bool, limit int) (page []polling.Item[Confirmation], resultErr error) {
	columns := confirmationColumns(restore)
	table := Confirmation{restore: restore}.table()
	// 先按租户轮转，再按最早到期和唯一主键截页。失败项领取时已后移，不能长期占住页首。
	rank := sql.RowNumber().PartitionBy("tenant_id").OrderBy("next_attempt_at", "record_id")
	query, args := sql.Dialect(db.AuditDialect()).Select(columns...).From(sql.Table(table)).
		Where(sql.And(sql.EQ("source_deployment_id", r.producer.SourceDeploymentID),
			sql.EQ("source_service", r.sourceService), sql.LTE("next_attempt_at", now))).
		OrderExpr(rank).OrderBy("next_attempt_at", "record_id").Limit(limit).Query()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := rows.Close(); resultErr == nil {
			resultErr = err
		}
	}()
	var items []polling.Item[Confirmation]
	for rows.Next() {
		item := Confirmation{restore: restore}
		p := &item.record
		fields := []any{&p.RecordID, &p.TenantID, &p.ManagePlane, &p.SourceService, &p.SourceDeploymentID, &item.next, &item.attempts}
		if restore {
			fields = append(fields, &p.RestoredBizID, &p.ActorID, &p.ActorType)
		}
		if err := rows.Scan(fields...); err != nil {
			return nil, err
		}
		items = append(items, polling.Item[Confirmation]{TenantID: p.TenantID, Realm: meta.DefaultRealm, Key: table + "/" + p.RecordID, Value: item})
	}
	return items, rows.Err()
}

// binding 同时约束来源、租户、尝试次数及领取版本，恢复确认还须保持原经办人和目标不变。
func (c Confirmation) binding() *sql.Predicate {
	p := c.record
	where := sql.And(sql.EQ("record_id", p.RecordID), sql.EQ("tenant_id", p.TenantID),
		sql.EQ("manage_plane", p.ManagePlane), sql.EQ("source_service", p.SourceService), sql.EQ("source_deployment_id", p.SourceDeploymentID),
		sql.EQ("next_attempt_at", c.next), sql.EQ("attempts", c.attempts))
	if c.restore {
		where = sql.And(where, sql.EQ("restored_biz_id", p.RestoredBizID),
			sql.EQ("actor_id", p.ActorID), sql.EQ("actor_type", p.ActorType))
	}
	return where
}

func (r *Runtime) processConfirmation(ctx context.Context, item Confirmation) (result error) {
	db, err := r.acquireConfirmationStore()
	if err != nil {
		return err
	}
	defer r.wg.Done()
	p := item.record
	tenant, err := meta.GetTenantID(ctx)
	if err != nil || tenant != p.TenantID || p.SourceService != r.sourceService ||
		p.SourceDeploymentID != r.producer.SourceDeploymentID || p.RecordID == "" || item.attempts < 0 {
		return ErrUnavailable
	}
	ctx = WithServiceActor(ctx, r.sourceService)
	now := time.Now()
	if item.next > now.UnixMilli() {
		return nil
	}
	builder := sql.Dialect(db.AuditDialect())
	attempts := min(item.attempts+1, 7)
	next := now.Add(min(5*time.Second<<attempts, 5*time.Minute)).UnixMilli()
	query, args := builder.Update(item.table()).Set("attempts", attempts).Set("next_attempt_at", next).
		Where(item.binding()).Query()
	res, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	defer func() { r.metrics.replayed(ctx, item.restore, result) }()
	item.attempts, item.next = attempts, next
	// 只有原部署的确定性 stored/duplicate 回执通过校验，才能清理本次租约。
	confirmed := false
	if item.restore {
		r.confirmArchiveRestore(ctx, []PreparedRestore{p}, func(context.Context, []PreparedRestore) { confirmed = true })
	} else {
		record := PreparedRecord{RecordID: p.RecordID, TenantID: p.TenantID, ManagePlane: p.ManagePlane, SourceService: p.SourceService, SourceDeploymentID: p.SourceDeploymentID}
		r.confirmSoftDelete(ctx, []PreparedRecord{record}, func(context.Context, []PreparedRecord) { confirmed = true })
	}
	if !confirmed {
		return ErrUnavailable
	}
	query, args = builder.Delete(item.table()).Where(sql.And(item.binding(), sql.GT("next_attempt_at", time.Now().UnixMilli()))).Query()
	res, err = db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, err = res.RowsAffected(); err != nil || n != 1 {
		return ErrUnavailable
	}
	return nil
}
