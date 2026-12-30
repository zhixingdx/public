package cache

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/zhixingdx/public/api/fault"
)

// TableKeyPrefix 隔离表缓存编码。旧空串、业务锁与直接读写的 Redis 键均不参与表缓存。
// 三个操作使用值接收者，只在本次调用的副本中追加前缀，连接池仍由同一客户端管理。
const TableKeyPrefix = "table:v2:"

func (r RedisCache) DeleteTable(ctx context.Context, keys ...string) error {
	r.prefix += TableKeyPrefix
	return r.MDel(ctx, keys...)
}

// 仅保留内部标记，其他字符串按原值存取。集合的原始 JSON 仍可由业务层整批校验。
const (
	missingValue  = "\x00pivot:absent"
	loadingPrefix = "\x00pivot:loading:"
)

func isLoading(value string) bool { return strings.HasPrefix(value, loadingPrefix) }

// TableEntry.Token 非空表示本次未命中，原标记可用于条件回填。
// Negative 只表示已确认不存在，Value 允许为合法空串。
type TableEntry struct {
	Token    string
	Value    string
	Negative bool
	TTL      time.Duration
}

// 同一键的标记和内容互斥。提交后 DEL、刷新或过期都会使旧查询失去回填资格。
// 各脚本只访问一个键，可将多键请求按 Redis Cluster 的槽分发。
const beginLoad = `
local value = redis.call("GET", KEYS[1])
if value and (ARGV[2] == "0" or string.sub(value,1,#ARGV[3]) == ARGV[3]) then return value end
redis.call("SET", KEYS[1], ARGV[1], "EX", 30)
return ARGV[1]`

const finishLoad = `
if redis.call("GET", KEYS[1]) ~= ARGV[1] then return 0 end
redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
return 1`

func tableEntry(value string) TableEntry {
	switch {
	case isLoading(value):
		return TableEntry{Token: value}
	case value == missingValue:
		return TableEntry{Negative: true}
	default:
		return TableEntry{Value: value}
	}
}

// ReadTable 命中走 GET 批次，未命中时再用脚本复查并登记。
func (r RedisCache) ReadTable(ctx context.Context, keys []string, refresh bool) (map[string]TableEntry, error) {
	r.prefix += TableKeyPrefix
	if len(keys) == 0 {
		return nil, fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
	}
	data := make(map[string]TableEntry, len(keys))
	if !refresh && len(keys) == 1 {
		value, err := r.client.Get(ctx, r.prefix+keys[0]).Result()
		if err == nil {
			data[keys[0]] = tableEntry(value)
			return data, nil
		}
		if !errors.Is(err, redis.Nil) {
			return nil, err
		}
	} else if !refresh {
		raw, err := r.readValues(ctx, r.handleKeys(keys...))
		if err != nil {
			return nil, err
		}
		for key, value := range raw {
			data[strings.TrimPrefix(key, r.prefix)] = tableEntry(value)
		}
		if len(data) == len(keys) {
			return data, nil
		}
	}
	pipe := r.client.Pipeline()
	cmds := make(map[string]*redis.Cmd, len(keys)-len(data))
	for _, key := range keys {
		if _, ok := data[key]; ok {
			continue
		}
		cmds[key] = pipe.Eval(ctx, beginLoad, []string{r.prefix + key}, loadingPrefix+uuid.NewString(), refresh, writingPrefix)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	for key, cmd := range cmds {
		value, err := cmd.Text()
		if err != nil {
			return nil, err
		}
		data[key] = tableEntry(value)
	}
	return data, nil
}

func (r RedisCache) FillTable(ctx context.Context, entries map[string]TableEntry) (int, error) {
	r.prefix += TableKeyPrefix
	pipe := r.client.Pipeline()
	for key, row := range entries {
		if !isLoading(row.Token) || r.IsEmpty(row.Value) || isLoading(row.Value) || row.TTL <= 0 {
			return 0, fault.ErrorBadRequest("%s", r.lang.GetParameterErrorMsg(ctx))
		}
		if row.Negative {
			row.Value = missingValue
		}
		ttl := max(row.TTL.Milliseconds(), 1)
		pipe.Eval(ctx, finishLoad, []string{r.prefix + key}, row.Token, row.Value, ttl)
	}
	cmds, err := pipe.Exec(ctx)
	if err != nil {
		return 0, err
	}
	var skipped int
	for _, cmd := range cmds {
		if cmd.(*redis.Cmd).Val() == int64(0) {
			skipped++
		}
	}
	return skipped, nil
}
