package search

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
)

var (
	errNotConfigured = errors.New("未配置搜索服务")
	errUnavailable   = errors.New("搜索服务不可用")
	errIncomplete    = errors.New("搜索结果不完整")
	errInvalidPage   = errors.New("搜索响应格式异常")
	errInvalidQuery  = errors.New("搜索请求无效")
)

// PageFault 将搜索错误转为可供客户端区分和决定重试的安全错误，不暴露引擎响应与文档。
func PageFault(ctx context.Context, common *lang.CommonLang, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var reason, message string
	retryable := false
	switch {
	case errors.Is(err, errInvalidQuery):
		return fault.ErrorBadRequest("%s", common.GetParameterErrorMsg(ctx))
	case errors.Is(err, errNotConfigured):
		reason, message = "SEARCH_NOT_CONFIGURED", common.GetSearchNotConfiguredMsg(ctx)
	case errors.Is(err, errIncomplete):
		reason, message, retryable = "SEARCH_INCOMPLETE", common.GetSearchIncompleteMsg(ctx), true
	case errors.Is(err, errInvalidPage):
		reason, message = "SEARCH_INVALID_RESPONSE", common.GetSearchInvalidResponseMsg(ctx)
	default:
		reason, message, retryable = "SEARCH_UNAVAILABLE", common.GetSearchUnavailableMsg(ctx), true
	}
	return fault.ErrorServiceUnavailable("%s", message).WithMetadata(map[string]string{
		"reasonCode": reason,
		"retryable":  strconv.FormatBool(retryable),
	})
}

// pageResponse 保留必填字段的缺失状态，避免把不完整响应解成合法的零命中。
type pageResponse[T any] struct {
	ScrollID        string `json:"_scroll_id"`
	TimedOut        *bool  `json:"timed_out"`
	Errors          bool   `json:"errors"`
	TerminatedEarly bool   `json:"terminated_early"`
	Shards          struct {
		Total      *int  `json:"total"`
		Successful *int  `json:"successful"`
		Failed     *int  `json:"failed"`
		Failures   []any `json:"failures"`
	} `json:"_shards"`
	Hits struct {
		Total struct {
			Value    *int64 `json:"value"`
			Relation string `json:"relation"`
		} `json:"total"`
		Hits []pageHit[T] `json:"hits"`
	} `json:"hits"`
}

// pageHit 查询按文档和排序键检查，滚动对账只使用标识和版本条件。
type pageHit[T any] struct {
	Index       string `json:"_index"`
	ID          string `json:"_id"`
	Source      *T     `json:"_source"`
	Sort        []any  `json:"sort"`
	SeqNo       *int   `json:"_seq_no"`
	PrimaryTerm *int   `json:"_primary_term"`
}

// SearchPage 按服务内索引短名执行按相关性降序、文档 ID 升序排列的分页查询。
// 文档与游标必须属于同一完整页。任一命中损坏时返回零结果，调用方可保留原游标。
func SearchPage[T any](ctx context.Context, c *Client, index string, query map[string]any, id func(*T) *string) ([]*T, int64, []string, error) {
	if c == nil || c.client == nil {
		return nil, 0, nil, errNotConfigured
	}
	if strings.TrimSpace(index) == "" || id == nil {
		return nil, 0, nil, errInvalidQuery
	}
	var previousScore float64
	var previousID string
	if raw, ok := query["search_after"]; ok {
		after, ok := raw.([]string)
		if !ok || len(after) != 2 || strings.TrimSpace(after[1]) == "" {
			return nil, 0, nil, fmt.Errorf("%w: 游标缺少排序值或唯一键", errInvalidQuery)
		}
		score, err := strconv.ParseFloat(after[0], 64)
		if err != nil || math.IsNaN(score) || math.IsInf(score, 0) {
			return nil, 0, nil, fmt.Errorf("%w: 游标相关性无效", errInvalidQuery)
		}
		previousScore, previousID = score, after[1]
		// 对外游标是字符串对，引擎要求分数为数值。保留调用方请求以便原地重试。
		query = maps.Clone(query)
		query["search_after"] = []any{score, previousID}
	}
	body, err := toJSONReader(query)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("%w: 查询编码失败", errInvalidQuery)
	}
	var page pageResponse[T]
	resp, err := c.client.Client.Do(ctx, &opensearchapi.SearchReq{
		Indices: []string{c.GetIndexName(index)},
		Body:    body,
		Params:  opensearchapi.SearchParams{AllowPartialSearchResults: opensearch.ToPointer(false), TrackTotalHits: true},
	}, &page)
	if err != nil {
		// SDK 解码错误包含完整响应正文，日志与外部错误均不得保留该正文。
		if errors.Is(err, opensearch.ErrJSONUnmarshalBody) {
			return nil, 0, nil, fmt.Errorf("%w: 响应或文档解码失败", errInvalidPage)
		}
		if ctx.Err() != nil {
			return nil, 0, nil, ctx.Err()
		}
		return nil, 0, nil, errUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, nil, fmt.Errorf("%w: HTTP %d", errUnavailable, resp.StatusCode)
	}
	if err := page.checkCounts(query, previousID != ""); err != nil {
		return nil, 0, nil, err
	}
	return page.documents(id, previousScore, previousID)
}

// documents 核对每条命中的来源、唯一键与顺序，整页通过后才构建下一页游标。
func (p *pageResponse[T]) documents(id func(*T) *string, previousScore float64, previousID string) ([]*T, int64, []string, error) {
	items := make([]*T, 0, len(p.Hits.Hits))
	seen := make(map[string]bool, len(p.Hits.Hits))
	for i, hit := range p.Hits.Hits {
		if hit.Source == nil || strings.TrimSpace(hit.ID) == "" {
			return nil, 0, nil, fmt.Errorf("%w: 第 %d 条命中缺少来源或文档标识", errInvalidPage, i+1)
		}
		if seen[hit.ID] {
			return nil, 0, nil, fmt.Errorf("%w: 第 %d 条命中重复", errInvalidPage, i+1)
		}
		seen[hit.ID] = true
		if docID := id(hit.Source); docID == nil || *docID != hit.ID || len(hit.Sort) != 2 || hit.Sort[1] != hit.ID {
			return nil, 0, nil, fmt.Errorf("%w: 第 %d 条命中标识或排序键不一致", errInvalidPage, i+1)
		}
		score, ok := hit.Sort[0].(float64)
		if !ok || math.IsNaN(score) || math.IsInf(score, 0) {
			return nil, 0, nil, fmt.Errorf("%w: 第 %d 条命中分数无效", errInvalidPage, i+1)
		}
		if previousID != "" && (score > previousScore || (score == previousScore && hit.ID <= previousID)) {
			return nil, 0, nil, fmt.Errorf("%w: 第 %d 条命中排序未向后推进", errInvalidPage, i+1)
		}
		items = append(items, hit.Source)
		previousScore, previousID = score, hit.ID
	}
	var after []string
	if len(items) > 0 {
		after = []string{strconv.FormatFloat(previousScore, 'g', -1, 64), previousID}
	}
	return items, *p.Hits.Total.Value, after, nil
}

// checkCounts 核验分片、终止状态和命中数。续页总数包含游标之前的文档，允许返回空页。
func (p *pageResponse[T]) checkCounts(query map[string]any, continuation bool) error {
	s := p.Shards
	if p.Errors || p.TerminatedEarly || (p.TimedOut != nil && *p.TimedOut) || (s.Failed != nil && *s.Failed > 0) || len(s.Failures) > 0 {
		return errIncomplete
	}
	if p.TimedOut == nil || s.Total == nil || s.Successful == nil || s.Failed == nil ||
		*s.Total <= 0 || *s.Failed != 0 || *s.Successful < 0 || *s.Successful > *s.Total {
		return fmt.Errorf("%w: 缺少有效的分片或超时信息", errInvalidPage)
	}
	if *s.Successful < *s.Total {
		return errIncomplete
	}
	total := p.Hits.Total.Value
	count := int64(len(p.Hits.Hits))
	if total == nil || *total < count || p.Hits.Total.Relation != "eq" || p.Hits.Hits == nil {
		return fmt.Errorf("%w: 命中数无效", errInvalidPage)
	}
	if size, ok := query["size"].(int); ok && (count > int64(size) || (!continuation && count != min(*total, int64(size)))) {
		return fmt.Errorf("%w: 页大小与命中数不符", errInvalidPage)
	}
	return nil
}
