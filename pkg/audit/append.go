// Package audit 为业务服务提供审计信封与受控批量出站封装。
package audit

import (
	"context"
	"errors"
	"slices"

	pb "github.com/zhixingdx/public/api/base/audit/v1"
	"github.com/zhixingdx/public/pkg/audit/rule"
	"google.golang.org/protobuf/proto"
)

// Record 复用公开协议的不可变审计信封。
type Record = pb.RecordEnvelope

// Receipt 保留存储目标及接收状态，云 accepted 仅表示 Collector 本跳接收。
type Receipt = pb.RecordReceipt

// 追加、软删确认和恢复确认共用回执检查，不复制各方法的 Protobuf 消息。
type recordReceipts interface{ GetData() []*Receipt }

var (
	// ErrInvalidRecords 表示本地批次缺少身份或同一事件出现冲突，仅供内部诊断。
	ErrInvalidRecords = errors.New("invalid audit records")
	// ErrInvalidReceipt 表示远端回执与提交命令不一致，不能统计为成功。
	ErrInvalidReceipt = errors.New("invalid audit receipt")
)

// policyKey 对应服务端存储策略，跨策略混批会被整批拒绝。
type policyKey struct {
	service, action                   string
	version                           int32
	category, captureMode, deleteMode string
}

// recordPolicy 为即时提交与源库补投使用同一分组条件。
func recordPolicy(record *Record) policyKey {
	return policyKey{record.BizCall.Service, record.BizCall.Action, record.PolicyVersion, record.Category, record.CaptureMode, record.DeleteMode}
}

// BatchAppend 按精确策略键分组后分块，避免数据库与云路由混批及超过服务端 100 条上限。
// 返回的每条回执已校验，发生错误时保留此前已确认的回执；不自动重试或生成新事件 ID。
func (c *ProducerClient) BatchAppend(ctx context.Context, tenant string, records []*Record) ([]*Receipt, error) {
	return c.BatchAppendWithScope(ctx, tenant, IsManagePlane(ctx), records)
}

// BatchAppendWithScope 根据显式平面标识选择显式归属或租户上下文。
func (c *ProducerClient) BatchAppendWithScope(ctx context.Context, tenant string, managePlane bool, records []*Record) ([]*Receipt, error) {
	useManage := c.useManage(tenant, managePlane)
	rpc, callCtx, err := c.client(ctx, tenant, useManage)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, ErrInvalidRecords
	}
	groups := make(map[policyKey][]*Record)
	order := make([]policyKey, 0)
	seen := make(map[[2]string]*Record)
	for _, record := range records {
		if record == nil || record.EventId == "" || record.SourceDeploymentId == "" || record.BizCall.GetService() == "" || record.BizCall.GetAction() == "" || record.PolicyVersion <= 0 {
			return nil, ErrInvalidRecords
		}
		id := [2]string{record.SourceDeploymentId, record.EventId}
		if previous, ok := seen[id]; ok {
			if !proto.Equal(previous, record) {
				return nil, ErrInvalidRecords
			}
			continue
		}
		if _, err := RecordBytes(record); err != nil {
			return nil, err
		}
		seen[id] = record
		key := recordPolicy(record)
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], record)
	}
	// 保留同策略的批量原子性。所有分块均按实际请求（含管理面租户）预检，再发出首个 RPC。
	var batches [][]*Record
	for _, key := range order {
		for items := range slices.Chunk(groups[key], rule.MaxRecords) {
			var req proto.Message = &pb.AppendRecordsRequest{Items: items}
			if useManage {
				req = &pb.AppendPlatformRecordsRequest{TenantId: tenant, Items: items}
			}
			if proto.Size(req) > rule.BatchBytes {
				return nil, ErrProjection
			}
			batches = append(batches, items)
		}
	}
	var receipts []*Receipt
	for _, items := range batches {
		var reply recordReceipts
		if useManage {
			reply, err = rpc.AppendPlatformRecords(callCtx, &pb.AppendPlatformRecordsRequest{TenantId: tenant, Items: items})
		} else {
			reply, err = rpc.AppendRecords(callCtx, &pb.AppendRecordsRequest{Items: items})
		}
		if err != nil {
			return receipts, err
		}
		batchReceipts := reply.GetData()
		if !validReceipts(items, batchReceipts) {
			return receipts, ErrInvalidReceipt
		}
		receipts = append(receipts, batchReceipts...)
	}
	return receipts, nil
}

// validReceipts 拒绝缺失、重复、错位身份及与存储目标不相符的回执，防止假成功。
func validReceipts(records []*Record, receipts []*Receipt) bool {
	if len(records) != len(receipts) {
		return false
	}
	pending := make(map[[2]string]*Record, len(records))
	for _, record := range records {
		pending[[2]string{record.SourceDeploymentId, record.EventId}] = record
	}
	for _, receipt := range receipts {
		if receipt == nil {
			return false
		}
		key := [2]string{receipt.SourceDeploymentId, receipt.EventId}
		r := pending[key]
		if r == nil {
			return false
		}
		delete(pending, key)
		if r.Category == "data_retention" && r.CaptureMode == "resource_snapshot" && r.DeleteMode == "soft" {
			if receipt.StorageTarget != "database" || (receipt.Status != "stored" && receipt.Status != "duplicate") || receipt.RecordId == "" {
				return false
			}
		} else if receipt.StorageTarget != "cloud" || receipt.Status != "accepted" || receipt.RecordId != "" {
			return false
		}
	}
	return true
}
