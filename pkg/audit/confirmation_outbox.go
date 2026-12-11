package audit

import (
	"context"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
)

const (
	confirmationTable        = "audit_delete_confirmations"
	restoreConfirmationTable = "audit_restore_confirmations"
)

const confirmationDDL = `CREATE TABLE IF NOT EXISTS audit_delete_confirmations (
 record_id VARCHAR(128) NOT NULL PRIMARY KEY,
 tenant_id VARCHAR(63) NOT NULL,
 source_service VARCHAR(128) NOT NULL,
 source_deployment_id VARCHAR(128) NOT NULL,
 next_attempt_at BIGINT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0`

const restoreConfirmationDDL = `CREATE TABLE IF NOT EXISTS audit_restore_confirmations (
 record_id VARCHAR(128) NOT NULL PRIMARY KEY,
 tenant_id VARCHAR(63) NOT NULL,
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

// EnqueueDeleteConfirmations 必须与删除使用同一源库事务。提交前发生的所有失败都会撤销待办。
func EnqueueDeleteConfirmations(ctx context.Context, tx RecoveryStore, prepared []PreparedRecord) error {
	next := time.Now().Add(5 * time.Second).UnixMilli()
	for offset := 0; offset < len(prepared); offset += confirmMaxRecordIDs {
		builder := sql.Dialect(tx.AuditDialect()).Insert(confirmationTable).
			Columns("record_id", "tenant_id", "source_service", "source_deployment_id", "next_attempt_at")
		for _, item := range prepared[offset:min(offset+confirmMaxRecordIDs, len(prepared))] {
			if item.archiveBody != "" {
				statement, args := sql.Dialect(tx.AuditDialect()).Insert(largeSnapshotTable).Columns("tenant_id", "source_deployment_id", "record_id", "content").Values(item.TenantID, item.SourceDeploymentID, item.RecordID, item.archiveBody).Query()
				if _, err := tx.ExecContext(ctx, statement, args...); err != nil {
					return err
				}
			}
			builder.Values(item.RecordID, item.TenantID, item.SourceService, item.SourceDeploymentID, next)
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
			Columns("record_id", "tenant_id", "source_service", "source_deployment_id", "restored_biz_id", "actor_id", "actor_type", "next_attempt_at")
		for _, item := range prepared[offset:min(offset+confirmMaxRecordIDs, len(prepared))] {
			builder.Values(item.RecordID, item.TenantID, item.SourceService, item.SourceDeploymentID, item.RestoredBizID, item.ActorID, item.ActorType, next)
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
		query, args := sql.Dialect(db.AuditDialect()).Delete(confirmationTable).
			Where(sql.And(sql.In("record_id", ids...), sql.EQ("source_deployment_id", confirmed[0].SourceDeploymentID))).
			Query()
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
		query, args := sql.Dialect(db.AuditDialect()).Delete(restoreConfirmationTable).
			Where(sql.And(sql.In("record_id", ids...), sql.EQ("source_deployment_id", confirmed[0].SourceDeploymentID))).
			Query()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			r.logDiagnostic("confirm_restore_outbox_ack")
		}
	})
}

// StartConfirmationOutbox 验证运行库的表结构，然后启动每实例一个有界重放 worker。
func (r *Runtime) StartConfirmationOutbox(db RecoveryStore) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, spec := range []struct {
		table   string
		columns []string
	}{
		{largeSnapshotTable, []string{"tenant_id", "source_deployment_id", "record_id", "content"}},
		{confirmationTable, []string{"record_id", "tenant_id", "source_service", "source_deployment_id", "next_attempt_at", "attempts"}},
		{restoreConfirmationTable, []string{"record_id", "tenant_id", "source_service", "source_deployment_id", "restored_biz_id", "actor_id", "actor_type", "next_attempt_at", "attempts"}},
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
	if r.stopConfirmation == nil {
		ctx, cancel := context.WithCancel(context.Background())
		r.archiveStore = db
		r.stopConfirmation = cancel
		r.wg.Add(1)
		go r.runConfirmationOutbox(ctx, db)
	}
	return nil
}

func (r *Runtime) runConfirmationOutbox(ctx context.Context, db RecoveryStore) {
	defer r.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		batch, cancel := context.WithTimeout(ctx, 8*time.Second)
		if err := r.retryConfirmations(batch, db); err != nil && ctx.Err() == nil {
			r.logDiagnostic("confirm_outbox_query")
		}
		if err := r.retryRestoreConfirmations(batch, db); err != nil && ctx.Err() == nil {
			r.logDiagnostic("confirm_restore_outbox_query")
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type dueConfirmation struct {
	PreparedRecord
	nextAttempt int64
	attempts    int
}

func (r *Runtime) retryConfirmations(ctx context.Context, db RecoveryStore) error {
	builder := sql.Dialect(db.AuditDialect())
	query, args := builder.Select("record_id", "tenant_id", "source_service", "source_deployment_id", "next_attempt_at", "attempts").
		From(sql.Table(confirmationTable)).
		Where(sql.And(sql.EQ("source_deployment_id", r.producer.SourceDeploymentID), sql.LTE("next_attempt_at", time.Now().UnixMilli()))).
		OrderBy("next_attempt_at", "record_id").Limit(20).Query()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var due []dueConfirmation
	for rows.Next() {
		var item dueConfirmation
		if err := rows.Scan(&item.RecordID, &item.TenantID, &item.SourceService, &item.SourceDeploymentID, &item.nextAttempt, &item.attempts); err != nil {
			return err
		}
		due = append(due, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range due {
		attempts := min(item.attempts+1, 7)
		backoff := min(5*time.Second<<attempts, 5*time.Minute)
		next := time.Now().Add(backoff).UnixMilli()
		query, args := builder.Update(confirmationTable).Set("attempts", attempts).Set("next_attempt_at", next).
			Where(sql.And(sql.EQ("record_id", item.RecordID), sql.EQ("next_attempt_at", item.nextAttempt))).Query()
		result, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 1 {
			call, cancel := context.WithTimeout(ctx, 2*time.Second)
			r.confirmQueuedDeletes(call, db, []PreparedRecord{item.PreparedRecord})
			cancel()
		}
	}
	return nil
}

type dueRestoreConfirmation struct {
	PreparedRestore
	nextAttempt int64
	attempts    int
}

func (r *Runtime) retryRestoreConfirmations(ctx context.Context, db RecoveryStore) error {
	builder := sql.Dialect(db.AuditDialect())
	query, args := builder.Select("record_id", "tenant_id", "source_service", "source_deployment_id", "restored_biz_id", "actor_id", "actor_type", "next_attempt_at", "attempts").
		From(sql.Table(restoreConfirmationTable)).
		Where(sql.And(sql.EQ("source_deployment_id", r.producer.SourceDeploymentID), sql.LTE("next_attempt_at", time.Now().UnixMilli()))).
		OrderBy("next_attempt_at", "record_id").Limit(20).Query()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var due []dueRestoreConfirmation
	for rows.Next() {
		var item dueRestoreConfirmation
		if err := rows.Scan(&item.RecordID, &item.TenantID, &item.SourceService, &item.SourceDeploymentID, &item.RestoredBizID, &item.ActorID, &item.ActorType, &item.nextAttempt, &item.attempts); err != nil {
			return err
		}
		due = append(due, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range due {
		attempts := min(item.attempts+1, 7)
		backoff := min(5*time.Second<<attempts, 5*time.Minute)
		next := time.Now().Add(backoff).UnixMilli()
		query, args := builder.Update(restoreConfirmationTable).Set("attempts", attempts).Set("next_attempt_at", next).
			Where(sql.And(sql.EQ("record_id", item.RecordID), sql.EQ("next_attempt_at", item.nextAttempt))).Query()
		result, err := db.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 1 {
			call, cancel := context.WithTimeout(ctx, 2*time.Second)
			r.confirmQueuedRestores(call, db, []PreparedRestore{item.PreparedRestore})
			cancel()
		}
	}
	return nil
}
