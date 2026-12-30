package preference

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/zhixingdx/public/pkg/cache"
)

// preferenceCache 仅标记 Redis 读取故障，避免把主库、鉴权或取消错误误当作可降级失败。
type preferenceCache struct{ cache.Cache }

var errCacheRead = errors.New("偏好缓存读取失败")

const cacheTimeout = 300 * time.Millisecond

// ReadTable 给偏好读取独立超时，不让慢缓存耗尽整个请求预算。
func (c preferenceCache) ReadTable(ctx context.Context, keys []string, refresh bool) (map[string]cache.TableEntry, error) {
	bounded, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	entries, err := c.Cache.ReadTable(bounded, keys, refresh)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errCacheRead
	}
	return entries, nil
}

// FillTable 仍由公共表缓存核对回源标记；填充失败不向日志泄漏具体键名、正文或账号。
func (c preferenceCache) FillTable(ctx context.Context, entries map[string]cache.TableEntry) (int, error) {
	bounded, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	skipped, err := c.Cache.FillTable(bounded, entries)
	if err != nil {
		return skipped, ErrUnavailable
	}
	return skipped, nil
}

// DeleteTable 限制每次失效等待。提交后的独立上下文由 cache.Table 提供。
func (c preferenceCache) DeleteTable(ctx context.Context, keys ...string) error {
	bounded, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	return c.Cache.DeleteTable(bounded, keys...)
}

// invalidate 失效失败仅重试一次。已成功的业务提交不能因 Redis 故障被改判为失败。
func (s *Service) invalidate(ctx context.Context, owner Owner, keys ...Key) {
	if len(keys) == 0 {
		return
	}
	content := s.content(owner)
	for range 2 {
		if err := cache.DelTableCache(ctx, s.table, content, keys...); err == nil {
			return
		}
	}
	s.log.WithContext(ctx).Errorw("msg", "偏好缓存失效失败", "count", len(keys))
}

// content 批次仅回源未命中的精确键。仅为通过键和归属校验、经主库确认缺失的对象写入短期负缓存。
func (s *Service) content(owner Owner) *cache.TableContent[Key] {
	return &cache.TableContent[Key]{
		IsPreventPenetration: true,
		GetKey:               func(key Key) string { return (Record{Owner: owner, Key: key}).CacheKey() },
		GetValueMap: func(ctx context.Context, keys ...Key) (map[Key]string, error) {
			rows, err := s.load(ctx, owner, keys)
			if err != nil {
				return nil, err
			}
			values := make(map[Key]string, len(rows))
			for key, row := range rows {
				if key.ScopeKind == "account" {
					row.Owner.IdentityID = ""
				}
				encoded, err := json.Marshal(row)
				if err != nil {
					return nil, ErrUnavailable
				}
				values[key] = string(encoded)
			}
			return values, nil
		},
	}
}

// load 整批复核仓储输出。无关行或重复行都不能污染缓存或转化为缺省。
func (s *Service) load(ctx context.Context, owner Owner, keys []Key) (map[Key]Record, error) {
	rows, err := s.repo.LoadPreferences(ctx, owner, keys)
	if err != nil {
		return nil, err
	}
	requested := make(map[Key]bool, len(keys))
	for _, key := range keys {
		requested[key] = true
	}
	result := make(map[Key]Record, len(rows))
	for _, row := range rows {
		if !requested[row.Key] {
			return nil, ErrUnavailable
		}
		delete(requested, row.Key)
		if _, err := snapshot(owner, row); err != nil {
			return nil, err
		}
		result[row.Key] = row
	}
	return result, nil
}

// read 命中逐条校验。若缓存中记录的修订落后于客户端或记录已损坏，合并成一次主库复查。
func (s *Service) read(ctx context.Context, owner Owner, keys []Key, known map[Key]*int64) (map[Key]Snapshot, error) {
	raw, err := cache.MGetTableCache(ctx, s.table, s.content(owner), keys...)
	if err != nil && !errors.Is(err, errCacheRead) {
		return nil, err
	}
	result := make(map[Key]Snapshot, len(keys))
	var retry []Key
	for _, key := range keys {
		if err != nil {
			retry = append(retry, key)
			continue
		}
		data, exists := raw[key]
		if !exists {
			if rev := known[key]; rev != nil && *rev > 0 {
				retry = append(retry, key)
			}
			continue
		}
		var row Record
		if len(data) > 4*tableBytes || json.Unmarshal([]byte(data), &row) != nil || row.Key != key {
			retry = append(retry, key)
			continue
		}
		value, validation := snapshot(owner, row)
		if version := known[key]; validation != nil || (version != nil && *version > row.Revision) {
			retry = append(retry, key)
			continue
		}
		result[key] = value
	}
	if len(retry) > 0 {
		if err == nil {
			s.invalidate(ctx, owner, retry...)
		}
		if err := s.recheck(ctx, owner, retry, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// recheck 缓存异常或版本回退时限流、限时读主库，不做没有回源标记保护的回填。
func (s *Service) recheck(ctx context.Context, owner Owner, keys []Key, result map[Key]Snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.fallback <- struct{}{}:
		defer func() { <-s.fallback }()
	default:
		return ErrUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := s.load(bounded, owner, keys)
	if err != nil {
		return err
	}
	for key, row := range rows {
		value, err := snapshot(owner, row)
		if err != nil {
			return err
		}
		result[key] = value
	}
	return nil
}
