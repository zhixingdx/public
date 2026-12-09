// Package resourcemetadata 以 apicommon PB 为唯一数据模型，提供行业无关的元数据校验、复制与查询规范化。
package resourcemetadata

import "errors"

var (
	// ErrInvalidEntry 表示 value/document、space 或 name 不满足通用存储合同。
	ErrInvalidEntry = errors.New("resource metadata 条目无效")
	// ErrInvalidExpression 表示查询表达式结构、操作符或值合同无效。
	ErrInvalidExpression = errors.New("resource metadata 查询表达式无效")
	// ErrLimitExceeded 表示元数据状态或查询表达式超过已批准的在线预算。
	ErrLimitExceeded = errors.New("resource metadata 超过预算")
	// ErrInvalidLimits 表示调用方提供的状态或查询预算无效。
	ErrInvalidLimits = errors.New("resource metadata 预算无效")
)
