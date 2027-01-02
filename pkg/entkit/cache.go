package entkit

import (
	"context"
	"encoding/json"

	"github.com/zhixingdx/public/pkg/cache"
)

// ErrInvalidCacheScope 不携带缓存键、租户或行内容，避免错误出口泄露渠道信息。
var ErrInvalidCacheScope = cache.ErrInvalidScope

// TableCache 由服务装配，负责缓存命名空间、并发回填与失效。
type TableCache interface {
	GetTableCache(context.Context, *cache.TableContent[string]) (string, error)
	MDel(context.Context, ...string) error
}

// AllCache 绑定一张表在当前租户的缓存键和投影。投影只保留允许共享的列。
type AllCache[Row, Model any] struct {
	Store    TableCache
	Key      string
	TenantID string
	RowScope func(*Row) (tenantID string, eligible bool)
	// Project 在写入前和读出后裁剪禁采列，不改写原始行。
	Project            func(*Row) *Row
	PreventPenetration bool
	View               func(context.Context, *Row) *Model
}

// checkCacheRows 先核验完整集合，避免任何行在整批通过前被解密或用于选路。
func checkCacheRows[Row any](rows []*Row, tenantID string, scope func(*Row) (string, bool)) error {
	valid := cache.Scope[Row](func(row *Row) bool {
		tenant, eligible := scope(row)
		return tenant == tenantID && eligible
	})
	return valid.Check(rows...)
}

// Get 在未命中时通过服务的缓存实现回源。命中和回源返回的结果共用同一条解码路径。
func (c AllCache[Row, Model]) Get(ctx context.Context, load func(context.Context) ([]*Row, error)) ([]*Model, error) {
	if !cache.ValidTenantScope(c.TenantID) || c.RowScope == nil {
		return nil, ErrInvalidCacheScope
	}
	// 缓存实现可以合并多个请求。闭包只捕获所需的键与范围，避免复制整个缓存绑定和投影。
	key, tenantID, scope, project := c.Key, c.TenantID, c.RowScope, c.Project
	value, err := c.Store.GetTableCache(ctx, &cache.TableContent[string]{
		IsPreventPenetration: c.PreventPenetration,
		GetKey:               func(string) string { return key },
		GetValue: func(loadCtx context.Context, _ string) (string, error) {
			rows, err := load(loadCtx)
			if err != nil {
				return "", err
			}
			if err := checkCacheRows(rows, tenantID, scope); err != nil {
				return "", err
			}
			if project != nil {
				safe := make([]*Row, len(rows))
				for i, row := range rows {
					safe[i] = project(row)
				}
				rows = safe
			}
			data, err := json.Marshal(rows)
			return string(data), err
		},
	})
	if err != nil {
		return nil, err
	}
	var rows []*Row
	if err := json.Unmarshal([]byte(value), &rows); err != nil {
		return nil, err
	}
	if err := checkCacheRows(rows, tenantID, scope); err != nil {
		return nil, err
	}
	if project != nil {
		for i, row := range rows {
			rows[i] = project(row)
		}
	}
	return MapRows(ctx, rows, c.View), nil
}

// Invalidate 由写入方在提交后调用，空表和批量变更均只删除当前租户的同一个键。
func (c AllCache[Row, Model]) Invalidate(ctx context.Context) error {
	if !cache.ValidTenantScope(c.TenantID) {
		return ErrInvalidCacheScope
	}
	return c.Store.MDel(ctx, c.Key)
}
