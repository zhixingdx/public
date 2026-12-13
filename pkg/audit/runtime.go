package audit

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zhixingdx/public/api/apicommon/v1"
	pb "github.com/zhixingdx/public/api/base/audit/v1"
	"github.com/zhixingdx/public/api/config"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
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

// Runtime 统一同步存档和有界尽力发送，由接入服务的生命周期管理。
type Runtime struct {
	archiveStore     RecoveryStore
	producer         *ProducerClient
	logger           *log.Helper
	mu               sync.Mutex
	queue            chan TenantRecord
	bytes            int
	closed           bool
	wg               sync.WaitGroup
	stop             context.CancelFunc
	stopConfirmation context.CancelFunc
	dropped          atomic.Uint64
}

// NewRuntime 仅在显式接入服务创建发送 worker，缺少稳定来源时拒绝启动。
func NewRuntime(c *config.Config, service string, logger *log.Helper) (*Runtime, error) {
	producer, err := NewProducerClient(c, service)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Runtime{producer: producer, logger: logger, queue: make(chan TenantRecord, 1000), stop: cancel}
	for i := 0; i < 2; i++ {
		r.wg.Add(1)
		go r.sendLoop(ctx)
	}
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
	if meta.ValidTenantID(ctxTenant) && (r.producer == nil || r.producer.routeManage(ctxTenant) != nil) {
		return ctxTenant
	}
	return r.UnscopedTenant()
}

// ReadOwnPayload 通过生产者既有的连接回读审计正文，按管理面或门户面路由并由 base-audit 校验来源和记录访问。
func (r *Runtime) ReadOwnPayload(ctx context.Context, tenantID, service, recordID, purpose string) (*pb.PayloadReply, error) {
	if r.producer.useManage(tenantID, IsManagePlane(ctx)) {
		client, callCtx, err := r.producer.manageClient(ctx, tenantID)
		if err != nil {
			return nil, err
		}
		return client.GetPayload(callCtx, &pb.ManageGetPayloadRequest{
			TenantID: tenantID, RecordID: recordID, Purpose: purpose, SourceService: service, SourceDeploymentID: r.producer.SourceDeploymentID,
		})
	}
	client, callCtx, err := r.producer.tenantClient(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return client.GetPayload(callCtx, &pb.GetPayloadRequest{
		RecordID: recordID, Purpose: purpose, SourceService: service, SourceDeploymentID: r.producer.SourceDeploymentID,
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
	record.ActorID, record.ActorType = ResolveActor(ctx, policy.Service)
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
	if actor, err := meta.GetStudentID(ctx); err == nil && actor != "" {
		return actor, "student"
	}
	return fallbackService, "service"
}

// NewPreparedRestore 根据当前运行时部署来源与操作人上下文构造恢复确认待办。
func (r *Runtime) NewPreparedRestore(ctx context.Context, tenantID, service, recordID, restoredBizID string) PreparedRestore {
	actorID, actorType := ResolveActor(ctx, service)
	deployment := service + "/default"
	if r != nil && r.producer != nil && r.producer.SourceDeploymentID != "" {
		deployment = r.producer.SourceDeploymentID
	}
	return PreparedRestore{
		TenantID:           tenantID,
		SourceService:      service,
		SourceDeploymentID: deployment,
		RecordID:           recordID,
		RestoredBizID:      restoredBizID,
		ActorID:            actorID,
		ActorType:          actorType,
		ManagePlane:        IsManagePlane(ctx),
	}
}

// RecordBytes 在入队和 RPC 前校验实际信封预算；规范化尺寸以单条硬上限保守约束。
func RecordBytes(record *Record) (int, error) {
	if record == nil {
		return 0, ErrProjection
	}
	raw, err := protojson.Marshal(record)
	if err != nil || len(raw) > 96*1024 {
		return 0, ErrProjection
	}
	if record.CaptureMode == "resource_snapshot" {
		if _, err := CanonicalValue([]byte(record.Snapshot)); err != nil {
			return 0, err
		}
	}
	return len(raw), nil
}

// TryAppend 复制不可变事件且不等待队列空位，容量或编码失败只作安全诊断。
func (r *Runtime) TryAppend(event TenantRecord) {
	if r == nil {
		return
	}
	size, err := RecordBytes(event.Record)
	if err != nil || event.TenantID == "" {
		r.Diagnose("projection")
		return
	}
	if !event.ManagePlane && isMarkedManageEvent(event.Record.EventID) {
		event.ManagePlane = true
	}
	event.Record = proto.Clone(event.Record).(*Record)
	stage := ""
	r.mu.Lock()
	switch {
	case r.closed:
		stage = "closed"
	case r.bytes+size > 16*1024*1024:
		stage = "queue_bytes"
	default:
		select {
		case r.queue <- event:
			r.bytes += size
		default:
			stage = "queue_full"
		}
	}
	r.mu.Unlock()
	// 日志沿用统一安全诊断，放在队列锁外，避免日志写入拖住 worker 或 Close。
	if stage != "" {
		r.Diagnose(stage)
	}
}

// Diagnose 仅输出安全阶段分类，避免正文和底层 SQL/RPC 错误进入诊断。
func (r *Runtime) Diagnose(stage string) {
	if r == nil {
		return
	}
	r.dropped.Add(1)
	r.logDiagnostic(stage)
}

func (r *Runtime) logDiagnostic(stage string) {
	if r.logger != nil {
		r.logger.Warnw("audit_stage", stage)
	}
}

// Dropped 返回本进程普通事件丢弃及发送失败计数。
func (r *Runtime) Dropped() uint64 {
	if r == nil {
		return 0
	}
	return r.dropped.Load()
}

// sendLoop 在固定 worker 内发送事件，网络等待不会阻塞业务调用。
func (r *Runtime) sendLoop(parent context.Context) {
	defer r.wg.Done()
	for {
		select {
		case <-parent.Done():
			return
		case event, ok := <-r.queue:
			if !ok {
				return
			}
			size, _ := RecordBytes(event.Record)
			r.mu.Lock()
			r.bytes -= size
			r.mu.Unlock()
			ctx, cancel := context.WithTimeout(parent, 4*time.Second)
			_, err := r.producer.BatchAppendWithScope(ctx, event.TenantID, event.ManagePlane, []*Record{event.Record})
			cancel()
			if err != nil {
				r.Diagnose("append")
			}
		}
	}
}

// Close 最多等待五秒排空，之后取消发送，且不会向已关闭通道入队。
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
	if r.stopConfirmation != nil {
		r.stopConfirmation()
	}
	close(r.queue)
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	r.stop()
	r.producer.Close()
	r.wg.Wait()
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
		if event.TenantID == "" || event.Record == nil || event.Record.CaptureMode != "resource_snapshot" || event.Record.DeleteMode != "soft" {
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
		manage := parentManage || event.ManagePlane || isMarkedManageEvent(event.Record.EventID)
		if r.producer.useManage(event.TenantID, manage) {
			if r.producer.routeManage(event.TenantID) == nil {
				return nil, ErrUnavailable
			}
		} else if r.producer.route(event.TenantID) == nil {
			return nil, ErrUnavailable
		}
		event.ManagePlane = manage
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
		for offset := 0; offset < len(group); offset += 20 {
			batch := group[offset:min(offset+20, len(group))]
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
				byEvent[record.EventID] = record
			}
			for _, receipt := range receipts {
				if receipt.StorageTarget != "database" || receipt.RecordID == "" {
					return nil, ErrInvalidReceipt
				}
				record := byEvent[receipt.EventID]
				prepared = append(prepared, PreparedRecord{
					TenantID: batch[0].TenantID, SourceService: record.BizCall.Service,
					SourceDeploymentID: record.SourceDeploymentID, RecordID: receipt.RecordID,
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
