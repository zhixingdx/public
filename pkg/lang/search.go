package lang

import (
	"context"

	"github.com/zhixingdx/public/api/fault"
)

var (
	searchCatalog       = FaultCatalog{En: dfMsgMap, Zh: zhMsgMap, ZhHant: zhHKMsgMap, Ru: ruMsgMap}
	searchNotConfigured = searchCatalog.Define("search_not_configured", fault.ErrorServiceUnavailable,
		"Search is not enabled", "搜索服务未启用", "搜尋服務未啟用", "Поиск не включён")
	searchUnavailable = searchCatalog.Define("search_unavailable", fault.ErrorServiceUnavailable,
		"Search is temporarily unavailable. Please try again later", "搜索服务暂时不可用，请稍后重试", "搜尋服務暫時無法使用，請稍後重試", "Поиск временно недоступен. Повторите попытку позже")
	searchIncomplete = searchCatalog.Define("search_incomplete", fault.ErrorServiceUnavailable,
		"Search results are incomplete. Please try again", "搜索结果不完整，请重试", "搜尋結果不完整，請重試", "Результаты поиска неполные. Повторите попытку")
	searchInvalidResponse = searchCatalog.Define("search_invalid_response", fault.ErrorServiceUnavailable,
		"Search results are invalid. Please contact an administrator", "搜索结果异常，请联系管理员", "搜尋結果異常，請聯絡管理員", "Некорректные результаты поиска. Обратитесь к администратору")
)

// GetSearchNotConfiguredMsg 返回部署未启用搜索时的提示。
func (c *CommonLang) GetSearchNotConfiguredMsg(ctx context.Context) string {
	return c.getMsg(ctx, searchNotConfigured.Key, nil)
}

// GetSearchUnavailableMsg 提示搜索依赖暂时不可达。
func (c *CommonLang) GetSearchUnavailableMsg(ctx context.Context) string {
	return c.getMsg(ctx, searchUnavailable.Key, nil)
}

// GetSearchIncompleteMsg 提示搜索超时或部分分片失败，需要重试当前页。
func (c *CommonLang) GetSearchIncompleteMsg(ctx context.Context) string {
	return c.getMsg(ctx, searchIncomplete.Key, nil)
}

// GetSearchInvalidResponseMsg 提示搜索文档或响应损坏，需要人工处理。
func (c *CommonLang) GetSearchInvalidResponseMsg(ctx context.Context) string {
	return c.getMsg(ctx, searchInvalidResponse.Key, nil)
}
