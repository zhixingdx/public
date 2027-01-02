// Package audit 提供可找回删除的大正文存储，与业务删除共用源库事务。
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/zhixingdx/public/pkg/audit/rule"
	"google.golang.org/protobuf/proto"
)

const largeSnapshotTable = "audit_archive_bodies"

// 中央只保存已验证事件的引用，真实正文始终以租户、部署和中央回执联合寻址。
type archiveReference struct {
	ID       json.RawMessage       `json:"id"`
	TenantID json.RawMessage       `json:"tenantID,omitempty"`
	Body     *archiveBodyReference `json:"$pivotArchive,omitempty"`
}
type archiveBodyReference struct {
	Size   int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func createArchiveBodyStore(ctx context.Context, db RecoveryStore) error {
	column := "TEXT"
	suffix := ""
	if db.AuditDialect() == dialect.MySQL {
		column = "LONGTEXT"
		suffix = " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"
	}
	_, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS "+largeSnapshotTable+" (tenant_id VARCHAR(63) NOT NULL, source_deployment_id VARCHAR(128) NOT NULL, record_id VARCHAR(128) NOT NULL, content "+column+" NOT NULL, PRIMARY KEY (tenant_id, source_deployment_id, record_id))"+suffix)
	return err
}

// archiveEnvelope 将超出正文或信封预算的删除快照转成有摘要的引用，绝不截断字段。
func archiveEnvelope(record *Record) (*Record, string, error) {
	var ref archiveReference
	body := record.Snapshot
	if len(body) > rule.ArchiveBytes || json.Unmarshal([]byte(body), &ref) != nil || ref.Body != nil {
		return nil, "", ErrProjection
	}
	if id := ParseSnapshotID(ref.ID); id == "" || id != record.GetBizCall().GetBizId() {
		return nil, "", ErrProjection
	}
	if len(body) <= rule.BodyBytes {
		if _, err := RecordBytes(record); err == nil {
			return record, "", nil
		}
	}
	canonical, err := canonicalValue([]byte(body), rule.ArchiveBytes)
	if err != nil {
		return nil, "", ErrProjection
	}
	digest := sha256.Sum256(canonical)
	ref.Body = &archiveBodyReference{Size: len(canonical), SHA256: hex.EncodeToString(digest[:])}
	manifest, err := json.Marshal(ref)
	if err != nil {
		return nil, "", err
	}
	envelope := proto.Clone(record).(*Record)
	envelope.Snapshot = string(manifest)
	if _, err := RecordBytes(envelope); err != nil {
		return nil, "", err
	}
	return envelope, string(canonical), nil
}

func readArchiveBody(ctx context.Context, db RecoveryStore, tenant, deployment, record string, ref *archiveBodyReference) (content []byte, resultErr error) {
	if db == nil || ref.Size <= 0 || ref.Size > rule.ArchiveBytes || len(ref.SHA256) != sha256.Size*2 {
		return nil, ErrProjection
	}
	// 先在源库按字节过滤，避免把长度异常的 LONGTEXT 整段读入进程。
	matchSize := sql.P(func(b *sql.Builder) {
		b.WriteString("OCTET_LENGTH(").Ident("content").WriteString(") = ").Arg(ref.Size)
	})
	query, args := sql.Dialect(db.AuditDialect()).Select("content").From(sql.Table(largeSnapshotTable)).
		Where(sql.And(sql.EQ("tenant_id", tenant), sql.EQ("source_deployment_id", deployment), sql.EQ("record_id", record), matchSize)).Query()
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := rows.Close(); resultErr == nil {
			resultErr = err
		}
	}()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, ErrProjection
	}
	var body []byte
	if err := rows.Scan(&body); err != nil {
		return nil, err
	}
	if len(body) != ref.Size || fmt.Sprintf("%x", sha256.Sum256(body)) != ref.SHA256 {
		return nil, ErrProjection
	}
	return body, nil
}
