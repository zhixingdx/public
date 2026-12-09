// Package rag 导出 base-rag 跨服务运行时错误契约辅助函数。
package rag

import kratoserrors "github.com/go-kratos/kratos/v3/errors"

const (
	// ReasonIndexCollectionRebuildBatchPending 表示集合重建仍在分批创建来源任务，调用方应无损等待后重试。
	ReasonIndexCollectionRebuildBatchPending = "INDEX_COLLECTION_REBUILD_BATCH_PENDING"

	defaultRebuildBatchPendingMessage = "Collection rebuild jobs are being dispatched in batches. Retry shortly"
)

// ErrorIndexCollectionRebuildBatchPending 构造可跨 gRPC/HTTP 传递的集合重建等待状态（服务端出口会按请求语言本地化文案）。
func ErrorIndexCollectionRebuildBatchPending() *kratoserrors.Error {
	return kratoserrors.New(503, ReasonIndexCollectionRebuildBatchPending, defaultRebuildBatchPendingMessage)
}

// IsIndexCollectionRebuildBatchPending 判断远端错误是否为不消耗业务重试预算的集合重建等待状态。
func IsIndexCollectionRebuildBatchPending(err error) bool {
	if err == nil {
		return false
	}
	converted := kratoserrors.FromError(err)
	return converted.Code == 503 && converted.Reason == ReasonIndexCollectionRebuildBatchPending
}
