package audit

import (
	"context"
	"fmt"

	"entgo.io/ent"
	"github.com/google/uuid"
)

// MutationBatch 只处理已锁定或已新建的普通变更。归档删除走同步存档和独立确认。
// Event 使用每个对象的冻结值确定租户，不能从批次的第一个对象推断整批归属。
type MutationBatch[ID any] struct {
	IDs             []ID
	Before, After   map[string]Values
	Fields          []Field
	ExcludedColumns map[string]bool
	Event           func(context.Context, string, Values, string) TenantRecord
}

// Events 在事务内生成独立信封，投影不全或变更编码失败则拒绝整个写入。
func (b MutationBatch[ID]) Events(ctx context.Context, mutation ent.Mutation, result ent.Value) ([]TenantRecord, error) {
	action := "update"
	metadataUpdate := false
	switch mutation.Op() {
	case ent.OpCreate:
		action = "create"
	case ent.OpDelete, ent.OpDeleteOne:
		action = "hard_delete"
	default:
		// 整批共享同一组写入列，只判断一次，不逐行读取被排除的值。
		metadataUpdate = b.updatedExcludedColumn(mutation, result)
	}
	operationID := uuid.NewString()
	var events []TenantRecord
	for _, typedID := range b.IDs {
		id := fmt.Sprint(typedID)
		values := b.After[id]
		if values == nil {
			values = b.Before[id]
		}
		event := b.Event(ctx, id, values, action)
		if values == nil || event.Record == nil || (action == "update" && (b.Before[id] == nil || b.After[id] == nil)) {
			return nil, ErrProjection
		}
		if action == "update" {
			changes, err := Changes(b.Fields, b.Before[id], b.After[id])
			if err != nil {
				return nil, err
			}
			if len(changes) == 0 {
				if !metadataUpdate {
					continue
				}
				event = b.Event(ctx, id, values, "update_metadata")
				if event.Record == nil {
					return nil, ErrProjection
				}
			} else {
				event.Record.Changes = changes
			}
		}
		event.Record.OperationId = operationID
		events = append(events, event)
	}
	return events, nil
}

// updatedExcludedColumn 对排除列只登记变更事实，不为未命中的批量更新生成事件。
func (b MutationBatch[ID]) updatedExcludedColumn(m ent.Mutation, result ent.Value) bool {
	if len(b.ExcludedColumns) == 0 {
		return false
	}
	if count, ok := result.(int); ok && count == 0 {
		return false
	}
	columns := append(m.Fields(), m.AddedFields()...)
	columns = append(columns, m.ClearedFields()...)
	// Ent 只为 JSON 数组提供逐字段 AppendedX，生成器负责汇总其存储列名。
	if extra, ok := m.(interface{ AuditAppendedFields() []string }); ok {
		columns = append(columns, extra.AuditAppendedFields()...)
	}
	for _, column := range columns {
		if b.ExcludedColumns[column] {
			return true
		}
	}
	return false
}
