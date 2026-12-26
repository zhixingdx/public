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
		field.String("state").MaxLen(31).Default("").Comment("来源处理进度").Annotations(ann.Field{PbIndex: a.Start + 5, OnlyData: true}),
		field.Int64("retryAt").Default(0).Comment("下次对账").Annotations(ann.Field{PbIndex: a.Start + 6, OnlyData: true}),
		field.Int64("expiresAt").Default(0).Comment("审批截止").Annotations(ann.Field{PbIndex: a.Start + 7, OnlyData: true}),
		field.Bytes("submission").MaxLen(2 << 20).Optional().Sensitive().Comment("待送审请求").Annotations(ann.Field{PbIndex: a.Start + 9, OnlyData: true}),
		field.String("requestDigest").MaxLen(64).Default("").Comment("来源命令摘要").Annotations(ann.Field{PbIndex: a.Start + 10, OnlyData: true}),
		field.String("processVersionID").MaxLen(15).Default("").Comment("流程版本").Annotations(ann.Field{PbIndex: a.Start + 11, OnlyData: true}),
		field.String("schemaVersionID").MaxLen(15).Default("").Comment("材料版本").Annotations(ann.Field{PbIndex: a.Start + 12, OnlyData: true}),
		field.String("bindingHash").MaxLen(64).Default("").Comment("流程绑定摘要").Annotations(ann.Field{PbIndex: a.Start + 13, OnlyData: true}),
		field.String("materialDigest").MaxLen(64).Default("").Comment("送审材料摘要").Annotations(ann.Field{PbIndex: a.Start + 14, OnlyData: true}),
		field.String("decisionID").MaxLen(15).Default("").Comment("整轮决定").Annotations(ann.Field{PbIndex: a.Start + 15, OnlyData: true}),
		field.String("approvalState").MaxLen(31).Default("").Comment("审批状态").Annotations(ann.Field{PbIndex: a.Start + 16, OnlyData: true}),
		field.String("executionState").MaxLen(31).Default("").Comment("执行状态").Annotations(ann.Field{PbIndex: a.Start + 17, OnlyData: true}),
		field.Int64("executionRevision").Default(0).Comment("执行修订").Annotations(ann.Field{PbIndex: a.Start + 18, OnlyData: true}),
		field.String("businessDigest").MaxLen(64).Default("").Comment("业务执行摘要").Annotations(ann.Field{PbIndex: a.Start + 19, OnlyData: true}),
		field.String("identityCode").MaxLen(63).Default("").Comment("送审时的成员身份").Annotations(ann.Field{PbIndex: a.Start + 20, OnlyData: true}),
		field.String("relatedInstanceID").MaxLen(15).Default("").Comment("关联的原申请").Annotations(ann.Field{PbIndex: a.Start + 21, OnlyData: true}),
	}
	if !a.ExistingRealm {
		fields = append(fields, field.String("realm").MaxLen(31).Default("").Comment("审批渠道").Annotations(ann.Field{PbIndex: a.Start + 8, OnlyData: true}))
	}
	return fields
}

func (ApprovalBinding) Indexes() []ent.Index {
	return []ent.Index{index.Fields("state", "retryAt", "id"), index.Fields("tenantID", "commandID").Unique(), index.Fields("tenantID", "instanceID", "round")}
}

// ApprovalExecution 为来源事务保存最小回报，不保存材料、附件或原始凭证。
type ApprovalExecution struct{ mixin.Schema }

func (ApprovalExecution) Fields() []ent.Field {
	return []ent.Field{
		field.String("realm").MaxLen(31).Default("").Comment("业务渠道").Annotations(ann.Field{PbIndex: 2, OnlyData: true}),
		field.String("action").MaxLen(127).Default("").Comment("来源动作").Annotations(ann.Field{PbIndex: 3, OnlyData: true}),
		field.String("instanceID").MaxLen(15).Default("").Comment("审批实例").Annotations(ann.Field{PbIndex: 4, OnlyData: true}),
		field.Int64("round").Default(0).Comment("审批轮次").Annotations(ann.Field{PbIndex: 5, OnlyData: true}),
		field.String("decisionID").MaxLen(15).Default("").Comment("整轮决定").Annotations(ann.Field{PbIndex: 6, OnlyData: true}),
		field.Int64("revision").Default(0).Comment("执行修订").Annotations(ann.Field{PbIndex: 7, OnlyData: true}),
		field.String("state").MaxLen(31).Default("").Comment("执行状态").Annotations(ann.Field{PbIndex: 8, OnlyData: true}),
		field.String("reasonCode").MaxLen(63).Default("").Comment("可公开原因码").Annotations(ann.Field{PbIndex: 9, OnlyData: true}),
		field.String("businessRef").MaxLen(127).Default("").Comment("生效业务引用").Annotations(ann.Field{PbIndex: 10, OnlyData: true}),
		field.String("requestDigest").MaxLen(64).Default("").Comment("来源摘要").Annotations(ann.Field{PbIndex: 11, OnlyData: true}),
		field.Int64("nextAt").Default(0).Comment("下次投递时间").Annotations(ann.Field{PbIndex: 12, OnlyData: true}),
		field.Int64("leaseUntil").Default(0).Comment("投递租约").Annotations(ann.Field{PbIndex: 13, OnlyData: true}),
		field.Int64("attempts").Default(0).Comment("投递次数").Annotations(ann.Field{PbIndex: 14, OnlyData: true}),
		field.Int64("confirmedAt").Default(0).Comment("确认时间").Annotations(ann.Field{PbIndex: 15, OnlyData: true}),

		field.Bytes("decisionKey").MaxLen(4096).Sensitive().Comment("来源决定定位键").Annotations(ann.Field{PbIndex: 16, OnlyData: true}),
	}
}

func (ApprovalExecution) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenantID", "realm", "action", "instanceID", "round", "decisionID", "revision").Unique(),
		index.Fields("confirmedAt", "nextAt", "leaseUntil", "id"),
	}
}
