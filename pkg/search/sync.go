package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"github.com/redis/go-redis/v9"
	"github.com/zhixingdx/public/pkg/cache"
)

// SyncKey 只在本轮用于稳定翻页。不同轮次重扫边界秒，不持久化末条 ID。
type SyncKey struct {
	// At 是源行的更新时间。
	At time.Time
	// ID 是同一时刻的唯一排序键。
	ID string
}

// SyncWindow 固定一轮的上下界，After 仅用于本轮内的开区间续读。
type SyncWindow struct {
	// From 为含边界的起始时间，零值从头扫描。
	From time.Time
	// Until 为本轮冻结的 UTC 整秒上界，包含这一秒。
	Until time.Time
	// After 为上一批的末行键。
	After SyncKey
	// Limit 限制单页内存和批量写入规模。
	Limit int
}

// SyncPlan 将数据库访问限制在生成的、按模型和租户绑定的两个读操作内。
type SyncPlan struct {
	// verify 在每次写入前核对目标代次，并以本轮持有者的令牌主动续租。
	verify func() error
	// DB 负责在源库中记录进度。
	DB CheckpointDB
	// Dialect 为源库驱动。
	Dialect string
	// Redis 用于同一物理索引各同步范围互斥。
	Redis redis.UniversalClient
	// Index 是部署实际使用的索引名。
	Index string
	// Tenants 是本轮租户集合，空集合表示全部。
	Tenants []string
	// TenantField 是文档内的租户字段。
	TenantField string
	// TypeField 与 TypeValue 共同限定共享索引的实体类型。
	TypeField string
	TypeValue string
	// Page 按时间与主键升序只读候选键。
	Page func(context.Context, SyncWindow) ([]SyncKey, error)
	// Read 在同一作用域内回源，只返回仍存活的文档。
	Read func(context.Context, []string) (map[string]any, error)
}

// indexGeneration 按真实物理索引和 UUID 区分重建代次。拒绝多目标别名，避免跨索引提交。
func (c *Client) indexGeneration(ctx context.Context, index string) (string, string, error) {
	meta, err := c.client.Indices.Get(ctx, opensearchapi.IndicesGetReq{Indices: []string{index}})
	if err != nil {
		return "", "", fmt.Errorf("读取搜索索引代次失败: %w", err)
	}
	if len(meta.Indices) == 1 {
		for physical, entry := range meta.Indices {
			var settings struct {
				Index struct {
					UUID string `json:"uuid"`
				} `json:"index"`
			}
			if err := json.Unmarshal(entry.Settings, &settings); err != nil {
				return "", "", fmt.Errorf("解析搜索索引代次失败: %w", err)
			}
			if physical != "" && settings.Index.UUID != "" {
				return physical, settings.Index.UUID, nil
			}
		}
	}
	return "", "", errors.New("搜索同步要求唯一物理索引及有效 UUID")
}

// SyncIndex 所有批次及要求的删除对账均确认后才比较版本提交进度。失败时下一轮重新读源库。
func (c *Client) SyncIndex(ctx context.Context, p SyncPlan, mode string, clean bool) (int64, int64, error) {
	if mode != "full" && mode != "incremental" {
		return 0, 0, errors.New("搜索同步模式无效")
	}
	if p.Page == nil || p.Read == nil || strings.TrimSpace(p.Index) == "" || strings.ContainsAny(p.Index, ",*?") ||
		(len(p.Tenants) > 0 && p.TenantField == "") || (p.TypeField == "") != (p.TypeValue == "") {
		return 0, 0, errors.New("搜索同步范围无效")
	}
	physical, uuid, err := c.indexGeneration(ctx, p.Index)
	if err != nil {
		return 0, 0, err
	}
	// 单租户和任意交叠集合共用物理索引锁。续租失效会取消本轮 DB、HTTP 与最终提交。
	ctx, refresh, release, err := cache.ObtainCheckedLock(ctx, p.Redis, "pivot:search:sync:"+physical, 90*time.Second, 0)
	if err != nil {
		return 0, 0, err
	}
	defer release()
	p.verify = func() error {
		if err := c.checkGeneration(ctx, p.Index, physical, uuid); err != nil {
			return err
		}
		return refresh()
	}
	if err = p.verify(); err != nil {
		return 0, 0, err
	}
	key := p.Index
	if p.TypeField != "" {
		key += ":" + p.TypeField + "=" + p.TypeValue
	}
	checkpoint, err := LoadCheckpoint(ctx, p.DB, p.Dialect, key, uuid, p.Tenants)
	if err != nil {
		return 0, 0, err
	}
	window := SyncWindow{Until: time.Now().UTC().Truncate(time.Second), Limit: 1000}
	if checkpoint.Through.After(window.Until) {
		return 0, 0, errors.New("搜索同步时钟落后于已提交的进度")
	}
	if mode == "incremental" {
		window.From = checkpoint.Through
	}
	count, err := c.copyWindow(ctx, physical, p, window)
	if err != nil {
		return count, 0, err
	}
	var removed int64
	reconcile := mode == "full" && clean
	if reconcile {
		if err = p.verify(); err != nil {
			return count, 0, err
		}
		removed, err = c.reconcile(ctx, physical, p)
		if err != nil {
			return count, removed, err
		}
	}
	if err = p.verify(); err != nil {
		return count, removed, err
	}
	return count, removed, checkpoint.Commit(ctx, window.Until, reconcile)
}

// checkGeneration 排队期间或处理过程中发生重建时，禁止把旧轮次的结果提交给新索引。
func (c *Client) checkGeneration(ctx context.Context, name, physical, uuid string) error {
	current, generation, err := c.indexGeneration(ctx, name)
	if err != nil {
		return err
	}
	if current != physical || generation != uuid {
		return ErrCheckpointConflict
	}
	return ctx.Err()
}

// copyWindow 使用固定上界防止持续写入延长扫描；任意失败都禁止推进持久进度。
func (c *Client) copyWindow(ctx context.Context, index string, p SyncPlan, w SyncWindow) (int64, error) {
	var count int64
	for {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		page, err := p.Page(ctx, w)
		if err != nil || len(page) == 0 {
			return count, err
		}
		if len(page) > w.Limit {
			return count, errors.New("搜索源页超过上限")
		}
		ids := make([]string, len(page))
		for i, key := range page {
			if key.ID == "" || key.At.Before(w.From) || key.At.After(w.Until) || key.At.Before(w.After.At) || (key.ID == w.After.ID && key.At.Equal(w.After.At)) {
				return count, errors.New("搜索源页未按时间与主键前进")
			}
			ids[i] = key.ID
			w.After = key
		}
		written, err := c.writeCurrent(ctx, index, p, ids)
		if err != nil {
			return count, err
		}
		count += int64(written)
		if len(page) < w.Limit {
			return count, nil
		}
	}
}

// writeCurrent 再次读取源库，避免分页后延迟提交的旧内容覆盖即时更新。并发变更持续不稳定时交还任务重试。
func (c *Client) writeCurrent(ctx context.Context, index string, p SyncPlan, ids []string) (int, error) {
	docs, err := p.Read(ctx, ids)
	if err != nil {
		return 0, err
	}
	for range 3 {
		if err = p.verify(); err != nil {
			return 0, err
		}
		if err = c.bulkIndex(ctx, index, docs, true); err != nil {
			return 0, err
		}
		current, err := p.Read(ctx, ids)
		if err != nil {
			return 0, err
		}
		if len(current) < len(ids) {
			// 扫描过程中物理删除的记录也需复核索引版本，不能覆盖已发生的恢复。
			if err := c.reconcileIDs(ctx, index, p, ids); err != nil {
				return 0, err
			}
		}
		if reflect.DeepEqual(docs, current) {
			return len(docs), nil
		}
		docs = current
	}
	return 0, errors.New("搜索同步期间源行持续变化")
}
