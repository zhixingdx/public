package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
)

// syncFilter 对索引扫描和数据库回读使用同一作用域，指定租户子集不能枚举集合外的删除候选。
func (p SyncPlan) syncFilter(ids []string) map[string]any {
	var filters []map[string]any
	if len(p.Tenants) > 0 {
		filters = append(filters, map[string]any{"terms": map[string]any{p.TenantField: p.Tenants}})
	}
	if p.TypeField != "" {
		filters = append(filters, map[string]any{"term": map[string]any{p.TypeField: p.TypeValue}})
	}
	if len(ids) > 0 {
		filters = append(filters, map[string]any{"ids": map[string]any{"values": ids}})
	}
	if len(filters) == 0 {
		return nil
	}
	return map[string]any{"bool": map[string]any{"filter": filters}}
}

// reconcile 以滚动快照分批取得候选，不在内存中积累全库 ID。
func (c *Client) reconcile(ctx context.Context, index string, p SyncPlan) (int64, error) {
	return c.checkOrphans(ctx, index, p, nil)
}

// reconcileIDs 仅复核当前批次，刷新后才能看见本轮刚写入的文档。
func (c *Client) reconcileIDs(ctx context.Context, index string, p SyncPlan, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := c.checkOrphans(ctx, index, p, ids)
	return err
}

// checkOrphans 回源确认缺失，并用索引的版本条件避免删除扫描后已被更新的文档。
func (c *Client) checkOrphans(ctx context.Context, index string, p SyncPlan, ids []string) (int64, error) {
	refresh, err := c.client.Indices.Refresh(ctx, &opensearchapi.IndicesRefreshReq{Indices: []string{index}})
	if err != nil {
		return 0, err
	}
	if refresh.Shards.Failed != 0 || refresh.Shards.Successful < 1 {
		return 0, errors.New("搜索对账前刷新分片失败")
	}
	var removed int64
	err = c.walkHits(ctx, index, p.syncFilter(ids), 500, func(hits []pageHit[json.RawMessage]) error {
		keys := make([]string, len(hits))
		for i, h := range hits {
			keys[i] = h.ID
		}
		live, err := p.Read(ctx, keys)
		if err != nil {
			return err
		}
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		var missing []string
		for _, h := range hits {
			if _, exists := live[h.ID]; exists {
				continue
			}
			if h.SeqNo == nil || h.PrimaryTerm == nil || *h.PrimaryTerm <= 0 || *h.SeqNo < 0 {
				return errors.New("删除候选缺少有效文档版本")
			}
			action := map[string]any{"_index": index, "_id": h.ID, "if_seq_no": *h.SeqNo, "if_primary_term": *h.PrimaryTerm}
			if err := enc.Encode(map[string]any{"delete": action}); err != nil {
				return err
			}
			missing = append(missing, h.ID)
		}
		if len(missing) == 0 {
			return nil
		}
		if err = p.verify(); err != nil {
			return err
		}
		ack, err := c.client.Bulk(ctx, opensearchapi.BulkReq{Body: &body})
		if err != nil {
			return fmt.Errorf("条件删除搜索文档失败: %w", err)
		}
		if err = verifyBulk("delete", index, missing, ack); err != nil {
			return err
		}
		for _, item := range ack.Items {
			if item["delete"].Status != http.StatusNotFound {
				removed++
			}
		}
		return nil
	})
	return removed, err
}

// verifyBulk 检查每个请求项的状态和身份，拒绝缺项、错位以及顶层错误标记与逐项结果不一致的响应。
func verifyBulk(operation, index string, ids []string, resp *opensearchapi.BulkResp) error {
	if resp == nil || len(resp.Items) != len(ids) {
		return errors.New("搜索批量响应项数不完整")
	}
	if err := collectBulkAPIErrors(operation, index, resp); err != nil {
		return err
	}
	for i, entry := range resp.Items {
		item, ok := entry[operation]
		if len(entry) != 1 || !ok || item.ID != ids[i] || item.Index != index {
			return errors.New("搜索批量响应与请求不匹配")
		}
		ok = operation == "index" && (item.Result == "updated" && item.Status == 200 || item.Result == "created" && item.Status == 201) ||
			operation == "delete" && (item.Result == "deleted" && item.Status == 200 || item.Result == "not_found" && item.Status == 404)
		if !ok || item.Error != nil || item.Shards.Failed != 0 {
			return &bulkFailure{message: fmt.Sprintf("搜索批量单项 %s 未确认，状态 %d", item.ID, item.Status), ids: []string{item.ID}}
		}
	}
	return nil
}

// walkHits 对账要求同一个滚动快照的精确总数和完整的每一页。取消时也回收最后一个有效游标。
func (c *Client) walkHits(ctx context.Context, index string, query map[string]any, size int, visit func([]pageHit[json.RawMessage]) error) error {
	body := map[string]any{"size": size, "_source": false, "sort": []string{"_doc"}, "seq_no_primary_term": true}
	if query != nil {
		body["query"] = query
	}
	reader, err := toJSONReader(body)
	if err != nil {
		return err
	}
	var req opensearch.Request = &opensearchapi.SearchReq{Indices: []string{index}, Body: reader, Params: opensearchapi.SearchParams{Scroll: time.Minute, TrackTotalHits: true, AllowPartialSearchResults: opensearch.ToPointer(false)}}
	var cursor string
	defer func() {
		if cursor != "" {
			cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = c.client.Scroll.Delete(cleanup, opensearchapi.ScrollDeleteReq{ScrollIDs: []string{cursor}})
		}
	}()
	var total, seen int64
	for {
		var page pageResponse[json.RawMessage]
		resp, err := c.client.Client.Do(ctx, req, &page)
		if err != nil || resp.StatusCode != http.StatusOK {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("搜索对账滚动页请求失败")
		}
		if page.ScrollID != "" {
			cursor = page.ScrollID
		}
		if err := page.checkCounts(body, seen > 0); err != nil {
			return err
		}
		if seen == 0 {
			total = *page.Hits.Total.Value
		}
		n := int64(len(page.Hits.Hits))
		if page.Hits.Hits == nil || *page.Hits.Total.Value != total || n != min(int64(size), total-seen) {
			return errors.New("搜索对账滚动页条数不完整")
		}
		if n == 0 {
			return nil
		}
		if page.ScrollID == "" {
			return errors.New("搜索对账滚动页缺少游标")
		}
		for _, hit := range page.Hits.Hits {
			if hit.ID == "" || hit.Index != index {
				return errors.New("搜索对账文档标识或物理索引不匹配")
			}
		}
		if err := visit(page.Hits.Hits); err != nil {
			return err
		}
		seen += n
		if seen == total {
			return nil
		}
		req = &opensearchapi.ScrollGetReq{ScrollID: cursor, Params: opensearchapi.ScrollGetParams{Scroll: time.Minute}}
	}
}
