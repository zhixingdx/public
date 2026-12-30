package cache

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/zhixingdx/public/api/fault"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Table 在服务内按 Redis 回源标记合并读取，失效后的请求不会加入旧查询。
type Table struct {
	cache               Cache
	guarded             bool
	log                 *log.Helper
	expireTime, timeout time.Duration
	loads               flights
	events              metric.Int64Counter
	wait                metric.Float64Histogram
}

// TableContent 的回源函数必须使用传入的上下文，不能捕获请求的取消信号。
type TableContent[T comparable] struct {
	IsPreventPenetration bool
	GetKey               func(T) string
	GetValue             func(context.Context, T) (string, error)
	GetValueMap          func(context.Context, ...T) (map[T]string, error)
}

// NewTable 要求调用方传入已校验的正秒数。服务配置通过 NewDataTableCache 填充缺省值。
func NewTable(cache Cache, expireTimeSecond int32, logger *log.Helper) *Table {
	if expireTimeSecond <= 0 {
		panic("表缓存有效期必须为正秒数")
	}
	meter := otel.Meter("github.com/zhixingdx/public/pkg/cache")
	events, _ := meter.Int64Counter("cache_table_events_total")
	wait, _ := meter.Float64Histogram("cache_table_wait_seconds", metric.WithUnit("s"))
	return &Table{cache: cache, log: logger, expireTime: time.Duration(expireTimeSecond) * time.Second, timeout: 5 * time.Second, events: events, wait: wait}
}

// 仅使用固定分类，禁止以缓存键、租户、用户或错误原文作为指标标签。
func (t *Table) record(ctx context.Context, event string, n int) {
	if n > 0 && t.events != nil {
		t.events.Add(ctx, int64(n), metric.WithAttributes(attribute.String("event", event)))
	}
}

func (t *Table) ttl(negative bool) time.Duration {
	ttl := t.expireTime
	if negative {
		ttl = min(ttl, time.Minute)
	}
	// 只提前过期，不延长业务设置的最大有效期。
	return ttl - rand.N(ttl/10)
}

func (t *Table) GetTableCache(ctx context.Context, content *TableContent[string]) (string, error) {
	return GetTableCache(ctx, t, content, "all")
}

// MDel 在写入提交后独立限时失效，返回失败供上层重试或报告。
func (t *Table) MDel(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t.timeout)
	defer cancel()
	var err error
	if r, ok := t.cache.(*RedisCache); t.guarded && ok {
		err = r.guardKeys(cacheCtx, keys, "delete", "")
	} else {
		err = t.cache.DeleteTable(cacheCtx, keys...)
	}
	if err != nil {
		t.record(cacheCtx, "invalidate_error", 1)
	}
	return err
}

func DelTableCache[T comparable](ctx context.Context, t *Table, content *TableContent[T], params ...T) error {
	keys := make([]string, len(params))
	for i, param := range params {
		keys[i] = content.GetKey(param)
	}
	return t.MDel(ctx, keys...)
}

func GetTableCache[T comparable](ctx context.Context, t *Table, content *TableContent[T], param T) (string, error) {
	values, err := readTable(ctx, t, content, []T{param}, false, true)
	if err != nil {
		return "", err
	}
	value, ok := values[param]
	if !ok {
		return "", fault.ErrorNotFound("%s", t.cache.GetNotFoundMsg(ctx))
	}
	return value, nil
}

func MGetTableCache[T comparable](ctx context.Context, t *Table, content *TableContent[T], params ...T) (map[T]string, error) {
	return readTable(ctx, t, content, params, false, false)
}

func SetTableCache[T comparable](ctx context.Context, t *Table, content *TableContent[T], param T) error {
	_, err := readTable(ctx, t, content, []T{param}, true, true)
	return err
}

func MSetTableCache[T comparable](ctx context.Context, t *Table, content *TableContent[T], params ...T) error {
	_, err := readTable(ctx, t, content, params, true, false)
	return err
}

var errInvalidKey = errors.New("缓存键与请求不匹配")

func readTable[T comparable](ctx context.Context, t *Table, c *TableContent[T], params []T, refresh, single bool) (map[T]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(params))
	lookup := make(map[string]T, len(params))
	for _, p := range params {
		key := c.GetKey(p)
		if prev, ok := lookup[key]; ok {
			if prev != p {
				return nil, errInvalidKey
			}
			continue
		}
		if key == "" {
			return nil, errInvalidKey
		}
		keys = append(keys, key)
		lookup[key] = p
	}
	entries, err := t.cache.ReadTable(ctx, keys, refresh)
	if err != nil {
		t.record(ctx, "read_error", 1)
		return nil, err
	}
	values := make(map[T]string, len(keys))
	var pending []loadKey
	for _, key := range keys {
		item, ok := entries[key]
		switch {
		case !ok:
			return nil, errInvalidKey
		case strings.HasPrefix(item.Value, writingPrefix):
			return nil, errChanging
		case item.Token != "":
			pending = append(pending, loadKey{key, item.Token})
		case item.Negative:
			t.record(ctx, "negative", 1)
		default:
			values[lookup[key]] = item.Value
		}
	}
	t.record(ctx, "hit", len(values))
	if len(pending) == 0 {
		return values, nil
	}
	t.record(ctx, "miss", len(pending))
	start := time.Now()
	results, err := t.loads.run(ctx, t.timeout, pending, single, func(loadCtx context.Context, group []loadKey) (map[string]string, error) {
		t.record(loadCtx, "load", 1)
		return loadTable(loadCtx, t, c, lookup, group, refresh, single)
	})
	if t.wait != nil {
		t.wait.Record(ctx, time.Since(start).Seconds())
	}
	if err != nil {
		return nil, err
	}
	for key, value := range results {
		values[lookup[key]] = value
	}
	return values, nil
}

// 回源结果仅按实际申请的键写入和返回，缺失与合法空串分开处理。
func loadTable[T comparable](ctx context.Context, t *Table, c *TableContent[T], lookup map[string]T, group []loadKey, refresh, single bool) (map[string]string, error) {
	params := make([]T, len(group))
	for i, slot := range group {
		params[i] = lookup[slot.key]
	}
	var data map[T]string
	var err error
	if single {
		var value string
		value, err = c.GetValue(ctx, params[0])
		if err == nil {
			data = map[T]string{params[0]: value}
		}
	} else {
		data, err = c.GetValueMap(ctx, params...)
	}
	if err != nil && (!single || !fault.IsNotFound(err)) {
		t.record(ctx, "load_error", 1)
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	values := make(map[string]string, len(group))
	entries := make(map[string]TableEntry, len(group))
	for i, slot := range group {
		value, ok := data[params[i]]
		if ok {
			values[slot.key] = value
		} else if !c.IsPreventPenetration {
			continue
		}
		entries[slot.key] = TableEntry{Token: slot.token, Value: value, Negative: !ok, TTL: t.ttl(!ok)}
	}
	if len(entries) > 0 {
		skipped, fillErr := t.cache.FillTable(ctx, entries)
		t.record(ctx, "stale", skipped)
		if fillErr != nil {
			t.record(ctx, "fill_error", 1)
			if refresh && err == nil {
				return nil, fillErr
			}
			t.log.WithContext(ctx).Errorw("msg", "表缓存回填失败", "error", fillErr)
		}
	}
	if err != nil {
		return nil, individuallyAbsent{err}
	}
	return values, nil
}
