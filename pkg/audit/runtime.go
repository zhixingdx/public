package audit

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/zhixingdx/public/api/apicommon/v1"
	pb "github.com/zhixingdx/public/api/base/audit/v1"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/pkg/audit/rule"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"go.opentelemetry.io/otel"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// ErrUnavailable 表示可靠存档依赖不可用，出站原始错误不进入用户消息。
var ErrUnavailable = errors.New("audit archive unavailable")

// DataPolicy 是 Schema 编译出的固定动作与投影配置。
type DataPolicy struct {
	Service             string
	ActionPrefix        string
	PolicyVersion       int32
	UpdatePolicyVersion int32
	Fields              []Field
}

// TenantRecord 冻结真实对象归属；出站租户不从后台 worker 上下文推断。
type TenantRecord struct {
	TenantID    string
	Record      *Record
	ManagePlane bool
}

// PreparedRecord 保存中央已确认的原存档身份，供源事务提交后确认。
type PreparedRecord struct {
	archiveBody        string
	TenantID           string
	SourceService      string
	SourceDeploymentID string
	RecordID           string
	ManagePlane        bool
}

// PreparedRestore 保存源库事务已落地的归档恢复事实，供提交后向 base-audit 确认。
type PreparedRestore struct {
	TenantID           string
	SourceService      string
	SourceDeploymentID string
	RecordID           string
	RestoredBizID      string
	ActorID            string
	ActorType          string
	ManagePlane        bool
}

// Runtime 统一同步存档与源库事务发件箱，由接入服务的生命周期管理。
type Runtime struct {
	metrics       runtimeMetrics
	archiveStore  RecoveryStore
	producer      *ProducerClient
	logger        *log.Helper
	mu            sync.Mutex
	outbox        RecoveryStore
	wake          chan struct{}
	closed        bool
	wg            sync.WaitGroup
	stop          context.CancelFunc
	sourceService string
}

// NewRuntime 校验稳定来源，普通投递在绑定本地发件箱后启动。
func NewRuntime(c *config.Config, service string, logger *log.Helper) (*Runtime, error) {
	producer, err := NewProducerClient(c, service)
	if err != nil {
		return nil, err
	}
	r := &Runtime{metrics: newRuntimeMetrics(otel.Meter("github.com/zhixingdx/public/pkg/audit")), producer: producer, sourceService: service, logger: logger}
	return r, nil
}

// UnscopedTenant 返回由部署显式声明的无租户列数据归属。未声明时此类事件无法归属。
func (r *Runtime) UnscopedTenant() string {
	if r == nil {
		return ""
	}
	return r.producer.unscopedTenant
}

// ResolveTenant 按业务资源租户优先、已认证上下文租户次之、无租户配置兜底的顺序解析事件归属租户。
// 当操作未绑定业务租户（如平台级直传签名或平台级工作流调度）时，可信内网模式优先归属到当前已认证的平台/调用租户；
// mTLS 证书模式下若当前上下文租户未单独配置工作负载证书，则回退到已绑定证书的 unscopedTenant。
func (r *Runtime) ResolveTenant(ctx context.Context, resourceTenantID string) string {
	resourceTenantID = strings.TrimSpace(resourceTenantID)
	if meta.ValidTenantID(resourceTenantID) {
		return resourceTenantID
	}
	if r == nil {
		return ""
	}
	ctxTenant := auth.StaffTenantID(ctx)
	if ctxTenant == "" && ctx != nil && !IsManagePlane(ctx) {
		if tenantID, err := meta.GetTenantID(ctx); err == nil {
			ctxTenant = strings.TrimSpace(tenantID)
		}
	}
	if meta.ValidTenantID(ctxTenant) && (r.producer == nil || r.producer.route(ctxTenant) != nil) {
		return ctxTenant
	}
	return r.UnscopedTenant()
}

// Payload 提供两种归属模式共有的审计正文投影。
type Payload interface {
	GetMetadata() *pb.RecordSummary
	GetKind() string
	GetChanges() []*pb.Change
	GetSnapshot() string
	GetOmittedFields() []string
	GetPayloadSchemaVersion() int32
}

// ReadOwnPayload 按冻结的资源租户选取生产者连接，来源和回读权限由审计服务核验。
func (r *Runtime) ReadOwnPayload(ctx context.Context, tenantID, service, recordID, purpose string) (Payload, error) {
	platform := r.producer.useManage(tenantID, IsManagePlane(ctx))
	client, callCtx, err := r.producer.client(ctx, tenantID, platform)
	if err != nil {
		return nil, err
	}
	if platform {
		return client.GetPlatformPayload(callCtx, &pb.GetPlatformPayloadRequest{
			TenantId: tenantID, RecordId: recordID, Purpose: purpose, SourceService: service, SourceDeploymentId: r.producer.SourceDeploymentID,
		})
	}
	return client.GetPayload(callCtx, &pb.GetPayloadRequest{
		RecordId: recordID, Purpose: purpose, SourceService: service, SourceDeploymentId: r.producer.SourceDeploymentID,
	})
}

type serviceActorKey struct{}

// WithServiceActor 由完成调用方鉴权的业务入口设置。生成的实体审计与领域事件共用此服务主体。
func WithServiceActor(ctx context.Context, service string) context.Context {
	return context.WithValue(ctx, serviceActorKey{}, service)
}

// Record 根据源服务上下文冻结事件，不读取或解密业务 DTO。
func (r *Runtime) Record(ctx context.Context, policy DataPolicy, id, operation string) *Record {
	if r == nil {
		return nil
	}
	record := NewMetadataRecord(ctx, r.producer.SourceDeploymentID, &apicommon.BizCall{Service: policy.Service, Action: policy.ActionPrefix + "." + operation, BizId: id}, "data_change")
	record.PolicyVersion = policy.PolicyVersion
	if record.PolicyVersion <= 0 {
		record.PolicyVersion = 1
	}
	if operation == "update" && policy.UpdatePolicyVersion > 0 {
		record.PolicyVersion = policy.UpdatePolicyVersion
	}
	if operation == "create" {
		record.Category = "authorization"
	}
	if operation == "soft_delete.prepare" {
		record.Category = "data_retention"
		record.CaptureMode = "resource_snapshot"
		record.DeleteMode = "soft"
	}
	if operation == "hard_delete" {
		record.DeleteMode = "hard"
	}
	if operation == "update" {
		record.CaptureMode = "change_set"
	}
	record.Outcome = "success"
	record.ActorId, record.ActorType = ResolveActor(ctx, policy.Service)
	SetSourceMetadata(record, r.producer.SourceEnvironment, r.producer.ServiceVersion)
	return record
}

// ResolveActor 从可信调用上下文提取操作人标识与类型。
func ResolveActor(ctx context.Context, fallbackService string) (string, string) {
	if caller, _ := ctx.Value(serviceActorKey{}).(string); caller != "" {
		return caller, "service"
	}
	if actor, err := meta.GetStaffID(ctx); err == nil && actor != "" {
		return actor, "staff"
	}
	if actor, err := meta.GetMemberID(ctx); err == nil && actor != "" {
		return actor, "member"
	}
	if actor, err := meta.GetUserID(ctx); err == nil && actor != "" {
		return actor, "user"
	}
	return fallbackService, "service"
}

// NewPreparedRestore 根据当前运行时部署来源与操作人上下文构造恢复确认待办。
func (r *Runtime) NewPreparedRestore(ctx context.Context, tenantID, service, recordID, restoredBizID string) PreparedRestore {
	actorID, actorType := ResolveActor(ctx, service)
	deployment := service + "/default"
	manage := IsManagePlane(ctx)
	if r != nil && r.producer != nil && r.producer.SourceDeploymentID != "" {
		deployment = r.producer.SourceDeploymentID
		manage = r.producer.useManage(tenantID, manage)
	}
	return PreparedRestore{
		TenantID:           tenantID,
		SourceService:      service,
		SourceDeploymentID: deployment,
		RecordID:           recordID,
		RestoredBizID:      restoredBizID,
		ActorID:            actorID,
		ActorType:          actorType,
		ManagePlane:        manage,
	}
}

// RecordBytes 校验 PB 原始大小及来源 ProtoJSON 预算，返回后者的字节数。
func RecordBytes(record *Record) (int, error) {
	if record == nil || proto.Size(record) > rule.EnvelopeBytes || len(record.Detail) > rule.DetailBytes {
		return 0, ErrProjection
	}
	raw, err := protojson.Marshal(record)
	if err != nil || len(raw) > rule.EnvelopeBytes {
		return 0, ErrProjection
	}
	if err := checkChangeBody(record.Changes); err != nil {
		return 0, err
	}
	if record.CaptureMode == "resource_snapshot" || record.Snapshot != "" {
		if _, err := CanonicalValue([]byte(record.Snapshot)); err != nil {
			return 0, err
		}
	}
	return len(raw), nil
}

// Diagnose 按固定阶段统计失败，禁止输出正文和底层 SQL 或 RPC 错误。
func (r *Runtime) Diagnose(stage string) {
	if r == nil {
		return
	}
	r.metrics.failure(stage)
	r.logDiagnostic(stage)
}

// logDiagnostic 仅记录固定阶段名。
func (r *Runtime) logDiagnostic(stage string) {
	if r.logger != nil {
		r.logger.Warnw("audit_stage", stage)
	}
}

// Close 停止领取并取消本副本在途发送，未确认的源库记录留给下一轮补投。
func (r *Runtime) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	if r.stop != nil {
		r.stop()
	}
	r.mu.Unlock()
	r.wg.Wait()
	r.producer.Close()
}

// PrepareSoftDelete 在整个远端阶段共享四秒预算，只接受匹配的数据库持久化回执。
func (r *Runtime) PrepareSoftDelete(parent context.Context, events []TenantRecord) ([]PreparedRecord, error) {
	if r == nil || len(events) == 0 {
		return nil, ErrUnavailable
	}
	deadline := time.Now().Add(4 * time.Second)
	if callerDeadline, ok := parent.Deadline(); ok && callerDeadline.Before(deadline) {
		deadline = callerDeadline
	}
	// 存档租户已由 TenantRecord 冻结；仅继承取消与截止时间，避免入站元数据再次透传造成重复租户头。
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	stopCancel := context.AfterFunc(parent, cancel)
	defer func() {
		stopCancel()
		cancel()
	}()
	parentManage := IsManagePlane(parent)
	type groupKey struct {
		tenant, action string
		manage         bool
	}
	groups := map[groupKey][]TenantRecord{}
	bodies := map[*Record]string{}
	order := []groupKey{}
	for _, event := range events {
		if !confirmableTenant(ctx, event.TenantID) || event.Record == nil || event.Record.CaptureMode != "resource_snapshot" || event.Record.DeleteMode != "soft" {
			return nil, ErrProjection
		}
		envelope, body, err := archiveEnvelope(event.Record)
		if err != nil {
			return nil, err
		}
		if body != "" {
			bodies[envelope] = body
			event.Record = envelope
		}
		// 冻结本次归档实际使用的平面，补投不能随副本配置或请求上下文改变。
		manage := r.producer.useManage(event.TenantID, parentManage || event.ManagePlane)
		if r.producer.route(event.TenantID) == nil {
			return nil, ErrUnavailable
		}
		key := groupKey{event.TenantID, event.Record.BizCall.GetAction(), manage}
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], event)
	}
	prepared := []PreparedRecord{}
	for _, key := range order {
		group := groups[key]
		// 二十个单条96KiB上界同时约束原始和中央规范化总尺寸，不复制中央内容校验。
		for offset := 0; offset < len(group); offset += outboxBatch {
			batch := group[offset:min(offset+outboxBatch, len(group))]
			records := make([]*Record, len(batch))
			for i, item := range batch {
				records[i] = item.Record
			}
			receipts, err := r.producer.BatchAppendWithScope(ctx, batch[0].TenantID, key.manage, records)
			if err != nil || !validReceipts(records, receipts) {
				return nil, ErrUnavailable
			}
			byEvent := map[string]*Record{}
			for _, record := range records {
				byEvent[record.EventId] = record
			}
			for _, receipt := range receipts {
				if receipt.StorageTarget != "database" || receipt.RecordId == "" {
					return nil, ErrInvalidReceipt
				}
				record := byEvent[receipt.EventId]
				prepared = append(prepared, PreparedRecord{
					TenantID: batch[0].TenantID, SourceService: record.BizCall.Service,
					SourceDeploymentID: record.SourceDeploymentId, RecordID: receipt.RecordId,
					ManagePlane: key.manage, archiveBody: bodies[record],
				})
			}
		}
	}
	return prepared, nil
}

// AppendRequired 复用生产者的已校验回执；敏感业务在确认前不能向调用方释放结果。
func (r *Runtime) AppendRequired(ctx context.Context, tenant string, records []*Record) error {
	if r == nil || r.producer == nil || len(records) == 0 {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, err := r.producer.BatchAppend(ctx, tenant, records)
	return err
}
