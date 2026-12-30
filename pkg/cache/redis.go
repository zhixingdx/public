// Package cache RedisCache
package cache

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/logger/kratoslog"
)

// RedisCache  实现 Cache 接口 RedisCache
type RedisCache struct {
	lang *lang.CommonLang
	// redis 连接池
	client redis.UniversalClient
	log    *log.Helper
	// 缓存前缀
	prefix string
}

// NewRedisCache 创建 RedisCache
func NewRedisCache(client redis.UniversalClient, prefix string, lang *lang.CommonLang, logger log.Logger) *RedisCache {
	if client == nil {
		panic("redis client 不能为空")
	}
	return &RedisCache{
		lang:   lang,
		client: client,
		prefix: prefix,
		log:    log.NewHelper(logger),
	}
}

// IsEmpty 判断缓存是否为空
func (r *RedisCache) IsEmpty(value string) bool {
	return value == missingValue
}

// Get 获取缓存
func (r *RedisCache) Get(ctx context.Context, key string) (string, error) {
	val, err := r.client.Get(ctx, r.prefix+key).Result()
	if err != nil || isLoading(val) {
		if errors.Is(err, redis.Nil) || isLoading(val) {
			return "", fault.ErrorNotFound("%s", r.lang.GetCacheNotFoundMsg(ctx))
		}
		r.log.Errorf("redis get key: %s error: %v", key, err)
	}
	return val, err
}

// MGet 批量获取缓存
func (r *RedisCache) MGet(ctx context.Context, keys ...string) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	return r.mGet(ctx, r.handleKeys(keys...)...)
}

// PrefixGet 前置匹配获取
func (r *RedisCache) PrefixGet(ctx context.Context, prefix string, scanCount int64) (map[string]string, error) {
	if strings.TrimSpace(prefix) == "" || scanCount < 0 {
		return nil, fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	data := make(map[string]string)
	var mu sync.Mutex
	err := r.scan(ctx, r.prefix+prefix, scanCount, func(keys []string) error {
		values, err := r.mGet(ctx, keys...)
		if err != nil {
			return err
		}
		mu.Lock()
		maps.Copy(data, values)
		mu.Unlock()
		return nil
	})
	if err != nil {
		r.log.Errorf("redis scan error: %v", err)
		return nil, fault.ErrorInternalServerError("%s", r.lang.GetCachePreMatchGetFailMsg(ctx))
	}
	return data, nil
}

// SCAN 的游标属于单个主节点。集群中每个节点单独扫描，按完整键路由批量读写。
func (r *RedisCache) scan(ctx context.Context, prefix string, count int64, visit func([]string) error) error {
	pattern := literalPattern(prefix)
	scan := func(ctx context.Context, client redis.Cmdable) error {
		var cursor uint64
		for {
			keys, next, err := client.Scan(ctx, cursor, pattern, count).Result()
			if err != nil {
				return err
			}
			if len(keys) > 0 {
				if err := visit(keys); err != nil {
					return err
				}
			}
			if next == 0 {
				return nil
			}
			cursor = next
		}
	}
	if cluster, ok := r.client.(*redis.ClusterClient); ok {
		return cluster.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error { return scan(ctx, node) })
	}
	return scan(ctx, r.client)
}

// Set 设置缓存
func (r *RedisCache) Set(ctx context.Context, key string, val string, expiration time.Duration) error {
	if r.IsEmpty(val) || isLoading(val) {
		return fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	return r.set(ctx, key, val, expiration)
}

func (r *RedisCache) set(ctx context.Context, key, val string, expiration time.Duration) error {
	err := r.client.Set(ctx, r.prefix+key, val, expiration).Err()
	if err != nil {
		r.log.Errorf("redis set key: %s error: %v", key, err)
		return fault.ErrorInternalServerError("%s", r.lang.GetCacheSetFailMsg(ctx))
	}
	return nil
}

// MSet 批量设置缓存
func (r *RedisCache) MSet(ctx context.Context, data map[string]string, expiration time.Duration) error {
	length := len(data)
	if length == 0 {
		return fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	// 使用 pipeline 批量设置
	pipe := r.client.Pipeline()
	defer pipe.Discard()
	for key, value := range data {
		if r.IsEmpty(value) || isLoading(value) {
			return fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
		}
		pipe.Set(ctx, r.prefix+key, value, expiration)
	}
	_, err := pipe.Exec(ctx)
	if err != nil {
		r.log.Errorf("redis pipe.Set keys: %d error: %v", len(data), err)
		return fault.ErrorInternalServerError("%s", r.lang.GetCacheMSetFailMsg(ctx))
	}
	return nil
}

// SetEmpty 设置空值 防止缓存穿透
func (r *RedisCache) SetEmpty(ctx context.Context, key string, expiration time.Duration) error {
	// 不需要再对 key 添加前缀 set 里添加了
	return r.set(ctx, key, missingValue, expiration)
}

// MSetEmpty 批量设置空值
func (r *RedisCache) MSetEmpty(ctx context.Context, keys []string, expiration time.Duration) error {
	if len(keys) == 0 {
		return fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	// 使用 pipeline 批量设置
	pipe := r.client.Pipeline()
	defer pipe.Discard()
	for _, key := range keys {
		pipe.Set(ctx, r.prefix+key, missingValue, expiration)
	}
	_, err := pipe.Exec(ctx)
	return err
}

// Del 删除缓存
func (r *RedisCache) Del(ctx context.Context, key string) error {
	err := r.client.Del(ctx, r.prefix+key).Err()
	if err != nil {
		r.log.Errorf("redis del key: %s error: %v", key, err)
		return fault.ErrorInternalServerError("%s", r.lang.GetCacheDelFailMsg(ctx))
	}
	return nil
}

// MDel 批量删除缓存
func (r *RedisCache) MDel(ctx context.Context, keys ...string) error {
	return r.mDel(ctx, r.handleKeys(keys...)...)
}

// SCAN 的前缀始终视为字面量，配置和调用方都不能扩大匹配范围。
var escapePattern = strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]")

func literalPattern(prefix string) string { return escapePattern.Replace(prefix) + "*" }

// PrefixDel 仅清理非空子前缀。
func (r *RedisCache) PrefixDel(ctx context.Context, prefix string, scanCount int64) error {
	if strings.TrimSpace(prefix) == "" {
		return fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	return r.deletePrefix(ctx, r.prefix+prefix, scanCount)
}

// Clear 没有配置命名空间时禁止清空共享 Redis。
func (r *RedisCache) Clear(ctx context.Context, scanCount int64) error {
	return r.deletePrefix(ctx, r.prefix, scanCount)
}

func (r *RedisCache) deletePrefix(ctx context.Context, prefix string, scanCount int64) error {
	if strings.TrimSpace(prefix) == "" || scanCount < 0 {
		return fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	if err := r.scan(ctx, prefix, scanCount, func(keys []string) error { return r.mDel(ctx, keys...) }); err != nil {
		r.log.Errorf("redis scan error: %v", err)
		return fault.ErrorInternalServerError("%s", r.lang.GetCachePreMatchDelFailMsg(ctx))
	}
	return nil
}

// Close 关闭缓存
func (r *RedisCache) Close() error {
	return r.client.Close()
}

// GetType 获取缓存类型
func (r *RedisCache) GetType() string {
	return "redis"
}

// GetPrefix 获取缓存的 key 前缀
func (r *RedisCache) GetPrefix() string {
	return r.prefix
}

// 处理 keys 前缀
func (r *RedisCache) handleKeys(keys ...string) []string {
	if r.prefix == "" {
		return keys
	}
	if len(keys) == 0 {
		return nil
	}
	newKeys := make([]string, len(keys))
	for i, key := range keys {
		newKeys[i] = r.prefix + key
	}
	return newKeys
}

// readValues 输入键已经带前缀。单机用 MGET，集群按槽路由各个 GET，避免跨槽命令。
func (r *RedisCache) readValues(ctx context.Context, keys []string) (map[string]string, error) {
	data := make(map[string]string, len(keys))
	_, cluster := r.client.(*redis.ClusterClient)
	for len(keys) > 0 {
		n := min(len(keys), 1000)
		if !cluster {
			values, err := r.client.MGet(ctx, keys[:n]...).Result()
			if err != nil {
				return nil, err
			}
			for i, value := range values {
				if v, ok := value.(string); ok {
					data[keys[i]] = v
				}
			}
		} else {
			pipe := r.client.Pipeline()
			cmds := make([]*redis.StringCmd, n)
			for i, key := range keys[:n] {
				cmds[i] = pipe.Get(ctx, key)
			}
			if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
				return nil, err
			}
			for i, cmd := range cmds {
				value, err := cmd.Result()
				if errors.Is(err, redis.Nil) {
					continue
				}
				if err != nil {
					return nil, err
				}
				data[keys[i]] = value
			}
		}
		keys = keys[n:]
	}
	return data, nil
}

func (r *RedisCache) mGet(ctx context.Context, keys ...string) (map[string]string, error) {
	data, err := r.readValues(ctx, keys)
	if err != nil {
		r.log.Errorf("redis mGet count: %d error: %v", len(keys), err)
		return nil, fault.ErrorInternalServerError("%s", r.lang.GetCacheMGetFailMsg(ctx))
	}
	maps.DeleteFunc(data, func(_ string, value string) bool { return isLoading(value) })
	return data, nil
}

// mDel 删除不处理前缀
func (r *RedisCache) mDel(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	var err error
	if _, cluster := r.client.(*redis.ClusterClient); cluster && len(keys) > 1 {
		pipe := r.client.Pipeline()
		for _, key := range keys {
			pipe.Del(ctx, key)
		}
		_, err = pipe.Exec(ctx)
	} else {
		err = r.client.Del(ctx, keys...).Err()
	}
	if err != nil {
		r.log.Errorf("redis mDel count: %d error: %v", len(keys), err)
		return fault.ErrorInternalServerError("%s", r.lang.GetCacheMDelFailMsg(ctx))
	}
	return nil
}

// GetNotFoundMsg 获取缓存未找到的消息
func (r *RedisCache) GetNotFoundMsg(ctx context.Context, langs ...string) string {
	return r.lang.GetCacheNotFoundMsg(ctx, langs...)
}
