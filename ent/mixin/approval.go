package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
)

// ApprovalBinding 将运行字段留在来源服务。Start 指定首个内部字段编号。
type ApprovalBinding struct {
	mixin.Schema
	Start int
	// ExistingRealm 复用资源可见性 mixin 的不可变渠道字段。
	ExistingRealm bool
	// OnHead 允许主表在发起首轮申请前将命令留空，避免多条未送审记录争用空字符串。
	OnHead bool
}

func (a ApprovalBinding) Fields() []ent.Field {
	command := field.String("commandID").MaxLen(64).NotEmpty()
	if a.OnHead {
		command.Optional()
	}
	fields := []ent.Field{
		field.String("processID").MaxLen(15).Default("").Comment("审批流程").Annotations(ann.Field{PbIndex: a.Start, OnlyData: true}),
		command.Comment("幂等键").Annotations(ann.Field{PbIndex: a.Start + 1, OnlyData: true}),
		field.String("instanceID").MaxLen(15).Default("").Comment("审批实例").Annotations(ann.Field{PbIndex: a.Start + 2, OnlyData: true}),
		field.Int64("sequence").Default(0).Comment("实例序号").Annotations(ann.Field{PbIndex: a.Start + 3, OnlyData: true}),
		field.Int64("round").Default(0).Comment("轮次").Annotations(ann.Field{PbIndex: a.Start + 4, OnlyData: true}),
		field.String("state").MaxLen(31).Default("").Comment("执行状态").Annotations(ann.Field{PbIndex: a.Start + 5, OnlyData: true}),
		field.Int64("retryAt").Default(0).Comment("下次对账").Annotations(ann.Field{PbIndex: a.Start + 6, OnlyData: true}),
		field.Int64("expiresAt").Default(0).Comment("审批截止").Annotations(ann.Field{PbIndex: a.Start + 7, OnlyData: true}),
		field.Bytes("submission").MaxLen(2 << 20).Optional().Sensitive().Comment("待送审请求").Annotations(ann.Field{PbIndex: a.Start + 9, OnlyData: true}),
		field.String("requestDigest").MaxLen(64).Default("").Comment("来源命令摘要").Annotations(ann.Field{PbIndex: a.Start + 10, OnlyData: true}),
	}
	if !a.ExistingRealm {
		fields = append(fields, field.String("realm").MaxLen(31).Default("").Comment("审批渠道").Annotations(ann.Field{PbIndex: a.Start + 8, OnlyData: true}))
	}
	return fields
}

func (ApprovalBinding) Indexes() []ent.Index {
	return []ent.Index{index.Fields("state", "retryAt", "id"), index.Fields("tenantID", "commandID").Unique(), index.Fields("tenantID", "instanceID", "round")}
}
