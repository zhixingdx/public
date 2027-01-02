package audit

import (
	"context"
	dbsql "database/sql"
	"encoding/json"
	"strconv"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/audit/rule"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RecoveryDDL 由资源所属服务创建，恢复回执和新实体使用同一事务。
const RecoveryDDL = "CREATE TABLE IF NOT EXISTS archive_recoveries (scope VARCHAR(64) NOT NULL, record_id VARCHAR(128) NOT NULL, resource VARCHAR(63) NOT NULL, new_id VARCHAR(64) NOT NULL, PRIMARY KEY (scope, record_id, resource))"

type RecoveryStore interface {
	AuditDialect() string
	QueryContext(context.Context, string, ...any) (*dbsql.Rows, error)
	ExecContext(context.Context, string, ...any) (dbsql.Result, error)
}

func ReadRecovery(ctx context.Context, db RecoveryStore, scope, record, resource string) (result string, resultErr error) {
	query, args := sql.Dialect(db.AuditDialect()).Select("new_id").From(sql.Table("archive_recoveries")).
		Where(sql.And(sql.EQ("scope", scope), sql.EQ("record_id", record), sql.EQ("resource", resource))).Query()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := rows.Close(); resultErr == nil {
			resultErr = err
		}
	}()
	if !rows.Next() {
		return "", rows.Err()
	}
	var id string
	err = rows.Scan(&id)
	return id, err
}

func SaveRecovery(ctx context.Context, db RecoveryStore, scope, record, resource, id string) error {
	query, args := sql.Dialect(db.AuditDialect()).Insert("archive_recoveries").
		Columns("scope", "record_id", "resource", "new_id").Values(scope, record, resource, id).Query()
	_, err := db.ExecContext(ctx, query, args...)
	return err
}

// SaveRecoveryAndEnqueueConfirm 在同一源库事务中登记幂等恢复映射并入队恢复确认待办。
func SaveRecoveryAndEnqueueConfirm(ctx context.Context, tx RecoveryStore, scope, record, resource, id string, confirm PreparedRestore) error {
	if err := SaveRecovery(ctx, tx, scope, record, resource, id); err != nil {
		return err
	}
	return EnqueueRestoreConfirmations(ctx, tx, []PreparedRestore{confirm})
}

// ReadConfirmedDeletion 校验归档确认、来源、资源和快照身份。业务层仍须校验当前权限与关联。
func (r *Runtime) ReadConfirmedDeletion(ctx context.Context, tenant, service, action, record, purpose string, resourceTenant bool) ([]byte, error) {
	if r == nil {
		return nil, fault.ErrorServiceUnavailable("读取删除归档失败")
	}
	if !resourceTenant {
		ctx = WithManagePlane(ctx)
	}
	readCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	payload, err := r.ReadOwnPayload(readCtx, tenant, service, record, purpose)
	if err != nil {
		switch status.Code(err) {
		case codes.NotFound:
			return nil, fault.ErrorNotFound("删除归档不存在")
		case codes.PermissionDenied, codes.Unauthenticated:
			return nil, fault.ErrorForbidden("无权读取删除归档")
		default:
			return nil, fault.ErrorServiceUnavailable("读取删除归档失败")
		}
	}
	metadata := payload.GetMetadata()
	call := metadata.GetBizCall()
	softStatus := metadata.GetSoftDeleteStatus()
	if metadata.GetTenantId() != tenant || metadata.GetRecordId() != record ||
		(softStatus != "deletion_confirmed" && softStatus != "restored") || call.GetService() != service ||
		call.GetAction() != action || payload.GetKind() != "deleted_snapshot" {
		return nil, fault.ErrorNotFound("删除归档不存在")
	}
	if len(payload.GetSnapshot()) > rule.BodyBytes {
		return nil, fault.ErrorInternalServerError("删除归档引用无效")
	}
	snapshot := []byte(payload.GetSnapshot())
	var ref archiveReference
	if json.Unmarshal(snapshot, &ref) != nil {
		return nil, fault.ErrorInternalServerError("删除归档引用无效")
	}
	if ref.Body != nil {
		if ParseSnapshotID(ref.ID) != call.GetBizId() || (resourceTenant && ValueText(ref.TenantID) != tenant) {
			return nil, fault.ErrorNotFound("删除归档与资源归属不一致")
		}
		r.mu.Lock()
		db := r.archiveStore
		r.mu.Unlock()
		snapshot, err = readArchiveBody(ctx, db, tenant, r.producer.SourceDeploymentID, record, ref.Body)
		if err != nil {
			return nil, fault.ErrorInternalServerError("删除归档正文校验失败")
		}
	}
	var identity struct {
		ID       json.RawMessage `json:"id"`
		TenantID string          `json:"tenantID"`
	}
	if json.Unmarshal(snapshot, &identity) != nil || (resourceTenant && identity.TenantID != tenant) {
		return nil, fault.ErrorNotFound("删除归档与资源归属不一致")
	}
	id := ParseSnapshotID(identity.ID)
	if id == "" || id != call.GetBizId() {
		return nil, fault.ErrorNotFound("删除归档与资源归属不一致")
	}
	return snapshot, nil
}

// ParseSnapshotID 解析快照中的字符串或正整数主键为统一字符串标识。
func ParseSnapshotID(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil && id != "" {
		return id
	}
	numericID, err := strconv.ParseInt(string(raw), 10, 64)
	if err == nil && numericID > 0 {
		return strconv.FormatInt(numericID, 10)
	}
	return ""
}
