// Package mixin 提供统一的标签数组字段契约（字段 tagIDs，数据库列 tag_ids）。
package mixin

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/mixin"
	"github.com/zhixingdx/public/ent/ann"
	"github.com/zhixingdx/public/ent/fieldrule"
)

const (
	// TagIDsPBIndex 是官方标签字段（tagIDs）的统一协议编号。
	TagIDsPBIndex = 250

	defaultTagTextMaxLen = 63
	defaultTagIDMaxLen   = 15
)

// TagMode 定义标签字段的存储粒度与默认索引/检索语义。
type TagMode string

const (
	// TagModeText 表示自包含字符串标签（默认模式，多值索引单元素长度 63，默认 OR 筛选）。
	TagModeText TagMode = ""
	// TagModeID 表示关联同服务 Tag 表的 Sonyflake ID（多值索引单元素长度 15，默认 OR 筛选）。
	TagModeID TagMode = "id"
	// TagModeGroupedID 表示分组复合标签 ID（如 biz::groupID::tagID，多值索引单元素长度 63，默认组间 AND + 组内 OR）。
	TagModeGroupedID TagMode = "grouped_id"
)

// TagIDs 为实体提供统一命名的标签列表字段（API/Go 为 tagIDs/TagIDs，数据库列为 tag_ids）。
type TagIDs struct {
	mixin.Schema
	// Mode 控制默认单元素索引长度与查询语义；留空默认使用 TagModeText。
	Mode TagMode
	// QueryType 显式覆盖 JSON 数组查询语义（如 ann.JSONArrQueryTypeAnd）。
	QueryType ann.JSONArrQueryType
	// DisableQuery 关闭自动筛选条件与多值 JSON 数组索引，仅作为负载存取。
	DisableQuery bool
	// ItemMaxLen 显式覆盖多值 JSON 数组索引的单元素最大字符长度。
	ItemMaxLen int
}

// Fields 返回统一编号与默认空切片的 tagIDs JSON 字段定义。
func (m TagIDs) Fields() []ent.Field {
	annotation := ann.Field{
		PbIndex:             TagIDsPBIndex,
		IndexJSONArrItemLen: m.resolveItemMaxLen(),
		JSONArrQueryType:    m.resolveQueryType(),
	}
	if m.DisableQuery {
		annotation.IndexJSONArrItemLen = 0
		annotation.JSONArrQueryType = ""
		annotation.Query = ann.FieldQuery{Disabled: true}
	}
	rule := fieldrule.MaxRunes(m.resolveItemMaxLen())
	if m.Mode == TagModeID || m.Mode == TagModeGroupedID {
		rule = fieldrule.MaxBytes(m.resolveItemMaxLen())
	}
	return []ent.Field{stringList("tagIDs", "标签", rule, annotation)}
}

func (m TagIDs) resolveItemMaxLen() int {
	if m.ItemMaxLen > 0 {
		return m.ItemMaxLen
	}
	if m.Mode == TagModeID {
		return defaultTagIDMaxLen
	}
	return defaultTagTextMaxLen
}

func (m TagIDs) resolveQueryType() ann.JSONArrQueryType {
	if m.QueryType != "" {
		return m.QueryType
	}
	if m.Mode == TagModeGroupedID {
		return ann.JSONArrQueryTypeGroupAndItemOr
	}
	return ann.JSONArrQueryTypeDefault
}
