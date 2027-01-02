package audit

import (
	"context"
	"math"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

const (
	outboxTable = "audit_outbox"
	// 单信封最多 96 KiB。每批 20 条同时满足中央原始和规范化后的 2 MiB 预算。
	outboxBatch = 20
	outboxLease = 30 * time.Second
)

var outboxColumns = []string{"outbox_id", "source_service", "source_deployment_id", "tenant_id", "event_id", "manage_plane", "envelope", "created_at", "next_attempt_at"}

// CreateOutbox 仅在启用普通审计的服务建表。存储冻结的 PB 信封，重试不得重新生成事件或从请求读取归属。
func CreateOutbox(ctx context.Context, db RecoveryStore) error {
	blob := "MEDIUMBLOB"
	if db.AuditDialect() == dialect.Postgres {
		blob = "BYTEA"
	}
	ddl := `CREATE TABLE IF NOT EXISTS audit_outbox (
 outbox_id VARCHAR(36) PRIMARY KEY, source_service VARCHAR(128) NOT NULL,
 source_deployment_id VARCHAR(128) NOT NULL, tenant_id VARCHAR(63) NOT NULL,
 event_id VARCHAR(128) NOT NULL, manage_plane BOOLEAN NOT NULL, envelope ` + blob + ` NOT NULL,
 created_at BIGINT NOT NULL, next_attempt_at BIGINT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0,
 lease_id VARCHAR(36) NOT NULL DEFAULT '', last_error VARCHAR(32) NOT NULL DEFAULT '',
 UNIQUE(source_deployment_id,tenant_id,event_id)`
	if db.AuditDialect() == dialect.MySQL {
		ddl += ", KEY audit_outbox_due(source_deployment_id,next_attempt_at,outbox_id), KEY audit_outbox_lease(lease_id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"
	} else {
		ddl += ")"
	}
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return err
	}
	if db.AuditDialect() == dialect.Postgres {
		for _, stmt := range []string{"CREATE INDEX IF NOT EXISTS audit_outbox_due ON audit_outbox(source_deployment_id,next_attempt_at,outbox_id)", "CREATE INDEX IF NOT EXISTS audit_outbox_lease ON audit_outbox(lease_id)"} {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

// BindOutbox 先验源库结构，再启动仅响应提交信号的发送器。重启和 Temporal 补投直接回查同一张表。
func (r *Runtime) BindOutbox(db RecoveryStore) error {
	if r == nil || db == nil || r.producer == nil {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cols := append(append([]string(nil), outboxColumns...), "attempts", "lease_id", "last_error")
	q, args := sql.Dialect(db.AuditDialect()).Select(cols...).From(sql.Table(outboxTable)).Where(sql.EQ("outbox_id", "")).Query()
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.outbox != nil {
		return ErrUnavailable
	}
	parent, stop := context.WithCancel(context.Background())
	r.outbox, r.stop, r.wake = db, stop, make(chan struct{}, 1)
	r.wg.Go(func() {
		for {
			select {
			case <-parent.Done():
				return
			case <-r.wake:
				if err := r.DeliverOutbox(parent); err != nil && parent.Err() == nil {
					r.logDiagnostic("outbox_delivery")
				}
			}
		}
	})
	r.wake <- struct{}{}
	return nil
}

// OutboxBound 核实普通审计计划和当前源库的生产者使用相同部署身份。
func (r *Runtime) OutboxBound(service, deployment string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.closed && r.outbox != nil && r.sourceService == service && r.producer.SourceDeploymentID == deployment
}

// WakeOutbox 只能在源事务提交后调用。合并唤醒不会丢事件，唯一事实源是已提交的源库行。
func (r *Runtime) WakeOutbox() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// EnqueueMetadata 记录没有业务写事务的独立观察事件（如登录结果）。
// 单条 INSERT 自动提交后才唤醒投递。业务变更必须使用 Enqueue 绑定原事务，敏感读取使用 AppendRequired。
func (r *Runtime) EnqueueMetadata(ctx context.Context, event TenantRecord) error {
	if r == nil {
		return ErrUnavailable
	}
	if event.Record == nil || event.Record.CaptureMode != "metadata" || event.Record.DeleteMode != "" {
		return ErrProjection
	}
	r.mu.Lock()
	db := r.outbox
	r.mu.Unlock()
	if err := r.Enqueue(ctx, db, []TenantRecord{event}); err != nil {
		return err
	}
	r.WakeOutbox()
	return nil
}

// Enqueue 必须传当前业务写事务。校验、编码或任一分批写入失败均由调用者回滚整笔业务。
func (r *Runtime) Enqueue(ctx context.Context, tx RecoveryStore, events []TenantRecord) (err error) {
	if tx == nil || r == nil || r.producer == nil || !r.OutboxBound(r.sourceService, r.producer.SourceDeploymentID) {
		return ErrUnavailable
	}
	defer func() {
		if err != nil {
			r.Diagnose("enqueue")
		}
	}()
	// 整批预检后才执行分块 INSERT，尾部超限时不在调用者的事务中留下前缀。
	for _, event := range events {
		if !r.validOutboxRecord(event) || r.producer.route(event.TenantID) == nil {
			return ErrUnavailable
		}
		if _, err = RecordBytes(event.Record); err != nil {
			return err
		}
	}
	now := time.Now().UnixMilli()
	for offset := 0; offset < len(events); offset += outboxBatch {
		chunk := events[offset:min(offset+outboxBatch, len(events))]
		insert := sql.Dialect(tx.AuditDialect()).Insert(outboxTable).Columns(outboxColumns...)
		for _, event := range chunk {
			record := event.Record
			raw, encodeErr := proto.Marshal(record)
			if encodeErr != nil {
				return ErrProjection
			}
			insert.Values(uuid.NewString(), r.sourceService, r.producer.SourceDeploymentID, event.TenantID, record.EventId, event.ManagePlane || IsManagePlane(ctx), raw, now, now)
		}
		query, args := insert.Query()
		result, execErr := tx.ExecContext(ctx, query, args...)
		if execErr != nil {
			return execErr
		}
		if n, countErr := result.RowsAffected(); countErr != nil || n != int64(len(chunk)) {
			return ErrUnavailable
		}
	}
	return nil
}

// validOutboxRecord 只接受本服务的普通事件，禁止绕过归档回执要求。
func (r *Runtime) validOutboxRecord(event TenantRecord) bool {
	v := event.Record
	return v != nil && v.GetOccurredAt().IsValid() && v.GetOccurredAt().Nanos%1_000_000 == 0 && v.EventId != "" && v.OperationId != "" && v.SourceDeploymentId == r.producer.SourceDeploymentID &&
		v.BizCall.GetService() == r.sourceService && v.BizCall.GetAction() != "" && v.PolicyVersion > 0 &&
		(v.CaptureMode == "metadata" || v.CaptureMode == "change_set") && v.Snapshot == "" &&
		(v.DeleteMode == "" || v.DeleteMode == "hard")
}

// outboxRow 只在 Activity 或提交后的短生命周期任务中使用，不写入 Temporal 历史与日志。
type outboxRow struct {
	TenantRecord
	id, eventID string
	attempts    int
	created     int64
}

// outboxScope 每次领取、回查和确认均校验当前部署，不能领取共享数据库中其他部署的记录。
func (r *Runtime) outboxScope() *sql.Predicate {
	return sql.And(sql.EQ("source_service", r.sourceService), sql.EQ("source_deployment_id", r.producer.SourceDeploymentID))
}

// dueOutboxIDs 用独立的快照读挑选已提交的候选项。若在 UPDATE 内嵌到期查询，
// InnoDB 会在到期索引上加共享范围锁，与业务事务插入唯一索引、到期索引的顺序相反。
func dueOutboxIDs(ctx context.Context, db RecoveryStore, due *sql.Predicate) (ids []string, err error) {
	q, args := sql.Dialect(db.AuditDialect()).Select("outbox_id").From(sql.Table(outboxTable)).
		Where(due).OrderBy("next_attempt_at", "outbox_id").Limit(outboxBatch).Query()
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
	}()
	err = sql.ScanSlice(rows, &ids)
	return ids, err
}

// outboxWrite 对已知主键的写入限定 MySQL 访问路径，防止小表或统计信息变化时重新扫描二级索引。
func outboxWrite(db RecoveryStore, remove bool) *sql.Builder {
	var b sql.Builder
	b.SetDialect(db.AuditDialect())
	if remove {
		if db.AuditDialect() == dialect.MySQL {
			return b.WriteString("DELETE audit_outbox FROM audit_outbox FORCE INDEX (PRIMARY)")
		}
		return b.WriteString("DELETE FROM audit_outbox")
	}
	b.WriteString("UPDATE audit_outbox")
	if db.AuditDialect() == dialect.MySQL {
		b.WriteString(" FORCE INDEX (PRIMARY)")
	}
	return &b
}

// claimOutbox 在同一次条件更新中重新核对部署和到期时间，候选集不代表已获租约。
func (r *Runtime) claimOutbox(ctx context.Context, db RecoveryStore, lease string) (claimed []outboxRow, resultErr error) {
	builder := sql.Dialect(db.AuditDialect())
	now := time.Now()
	due := func() *sql.Predicate { return sql.And(r.outboxScope(), sql.LTE("next_attempt_at", now.UnixMilli())) }
	ids, err := dueOutboxIDs(ctx, db, due())
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	keys := make([]any, len(ids))
	for i, id := range ids {
		keys[i] = id
	}
	q, args := outboxWrite(db, false).WriteString(" SET lease_id = ").Arg(lease).
		WriteString(", next_attempt_at = ").Arg(now.Add(outboxLease).UnixMilli()).
		WriteString(", attempts = attempts + 1 WHERE ").Join(sql.And(due(), sql.In("outbox_id", keys...))).Query()
	result, err := db.ExecContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	if n, countErr := result.RowsAffected(); countErr != nil || n == 0 {
		return nil, countErr
	}
	q, args = builder.Select("outbox_id", "tenant_id", "event_id", "manage_plane", "envelope", "created_at", "attempts").From(sql.Table(outboxTable)).
		Where(sql.And(r.outboxScope(), sql.EQ("lease_id", lease))).OrderBy("created_at", "outbox_id").Query()
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := rows.Close(); resultErr == nil {
			resultErr = err
		}
	}()
	var page []outboxRow
	for rows.Next() {
		var row outboxRow
		var data []byte
		if err := rows.Scan(&row.id, &row.TenantID, &row.eventID, &row.ManagePlane, &data, &row.created, &row.attempts); err != nil {
			return nil, err
		}
		row.Record = new(Record)
		if err := proto.Unmarshal(data, row.Record); err != nil || !r.validOutboxRecord(row.TenantRecord) || row.Record.EventId != row.eventID {
			row.Record = nil
		}
		if r.metrics.age != nil {
			r.metrics.age.Record(ctx, max(0, float64(now.UnixMilli()-row.created)/1000))
		}
		page = append(page, row)
	}
	return page, rows.Err()
}

// finishOutbox 仅删除本租约已校验的回执。异常保留原始内容和固定诊断分类，超过云接收窗口后转人工处理。
func (r *Runtime) finishOutbox(ctx context.Context, db RecoveryStore, lease string, group []outboxRow, result string) error {
	ids := make([]any, len(group))
	for i, row := range group {
		ids[i] = row.id
	}
	first := group[0]
	where := sql.And(r.outboxScope(), sql.EQ("tenant_id", first.TenantID), sql.EQ("manage_plane", first.ManagePlane),
		sql.EQ("lease_id", lease), sql.GT("next_attempt_at", time.Now().UnixMilli()), sql.In("outbox_id", ids...))
	stmt := outboxWrite(db, result == "accepted")
	if result != "accepted" {
		next := int64(math.MaxInt64)
		if result == "retry" {
			next = time.Now().Add(min(time.Second<<min(first.attempts, 9), 5*time.Minute)).UnixMilli()
		}
		stmt.WriteString(" SET lease_id = ").Arg("").WriteString(", last_error = ").Arg(result).WriteString(", next_attempt_at = ").Arg(next)
	}
	q, args := stmt.WriteString(" WHERE ").Join(where).Query()
	res, err := db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != int64(len(group)) {
		return ErrUnavailable
	}
	r.metrics.delivered(ctx, result, len(group))
	return nil
}

// sendOutbox 按来源、租户、平面和策略分组。首次批投失败后逐条重试，坏消息不长期阻塞同批其他事件。
func (r *Runtime) sendOutbox(ctx context.Context, db RecoveryStore, lease string, page []outboxRow) error {
	type groupKey struct {
		tenant   string
		manage   bool
		policy   policyKey
		separate string
	}
	groups := make(map[groupKey][]outboxRow)
	var order []groupKey
	for _, row := range page {
		key := groupKey{tenant: row.TenantID, manage: row.ManagePlane}
		if row.Record != nil {
			key.policy = recordPolicy(row.Record)
		}
		if row.Record == nil || row.attempts > 1 {
			key.separate = row.id
		}
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], row)
	}
	var failed error
	finish := func(rows []outboxRow, result string) {
		if result != "accepted" {
			r.Diagnose("append")
			failed = ErrUnavailable
		}
		if err := r.finishOutbox(ctx, db, lease, rows, result); err != nil {
			r.Diagnose("ack")
			failed = ErrUnavailable
		}
	}
	for _, key := range order {
		if ctx.Err() != nil {
			return ErrUnavailable
		}
		group := groups[key]
		if group[0].Record == nil {
			finish(group, "invalid")
			continue
		}
		// 前一组 RPC 可能跨过接收窗口。每组发送前按同一时刻逐条判断，不能用首条决定整组。
		cutoff := time.Now().Add(-7 * 24 * time.Hour).UnixMilli()
		ready := group[:0]
		var expired []outboxRow
		records := make([]*Record, 0, len(group))
		for _, row := range group {
			if row.Record.GetOccurredAt().AsTime().UnixMilli() < cutoff {
				expired = append(expired, row)
				continue
			}
			ready = append(ready, row)
			records = append(records, row.Record)
		}
		if len(ready) != 0 {
			call, cancel := context.WithTimeout(ctx, 4*time.Second)
			_, err := r.producer.BatchAppendWithScope(call, key.tenant, key.manage, records)
			cancel()
			if err != nil {
				finish(ready, "retry")
			} else {
				finish(ready, "accepted")
			}
		}
		if len(expired) != 0 {
			finish(expired, "expired")
		}
	}
	return failed
}

// DeliverOutbox 为提交后唤醒和 Temporal 计划共用的有界发送入口。剩余行、抢占失败及中断均可由后续轮次接管。
func (r *Runtime) DeliverOutbox(parent context.Context) error {
	r.mu.Lock()
	if r.closed || r.outbox == nil {
		r.mu.Unlock()
		return ErrUnavailable
	}
	db := r.outbox
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	for range 50 {
		lease := uuid.NewString()
		page, err := r.claimOutbox(ctx, db, lease)
		if err != nil {
			r.Diagnose("claim")
			return ErrUnavailable
		}
		if len(page) == 0 {
			return nil
		}
		if err = r.sendOutbox(ctx, db, lease, page); err != nil {
			return err
		}
		if len(page) < outboxBatch {
			return nil
		}
	}
	r.WakeOutbox()
	return nil
}
