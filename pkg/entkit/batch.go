package entkit

import (
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// BatchCreateInput 保持输入顺序，拒绝空批次和空记录。字段约束由与单条创建相同的 Proto 校验执行。
func BatchCreateInput[Input, Model any](rows []*Input, limit int, project func(*Input) *Model) []*Model {
	if len(rows) == 0 || limit > 0 && len(rows) > limit {
		return nil
	}
	out := make([]*Model, len(rows))
	for i, row := range rows {
		if row == nil {
			return nil
		}
		out[i] = project(row)
	}
	return out
}

type patchInput interface {
	proto.Message
	GetId() string
	GetUpdateMask() *fieldmaskpb.FieldMask
}

// BatchUpdateInput 逐行核对同一租户内的主键与字段掩码，整批合法后才交给一次批量写入。
// 生成的 Proto getter 对空行返回零值。重复主键可能造成顺序依赖，整批拒绝。
func BatchUpdateInput[Input patchInput, Model any](rows []Input, limit int, project func(Input) *Model, clearable ...string) []*Model {
	if len(rows) == 0 || limit > 0 && len(rows) > limit {
		return nil
	}
	seen := make(map[string]bool, len(rows))
	out := make([]*Model, len(rows))
	for i, row := range rows {
		id := row.GetId()
		if id == "" || seen[id] || !ValidPatch(row, row.GetUpdateMask(), clearable...) {
			return nil
		}
		seen[id] = true
		out[i] = project(row)
	}
	return out
}
