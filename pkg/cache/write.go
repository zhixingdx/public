package cache

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// 与回源标记共用原始表键。提交前原子替换旧内容，旧回源无法覆盖此标记。
// 同一成员的多个身份可能并发修改，各写入只释放自己的标记。进程中断后键到期重新回源。
const writingPrefix = "\x00pivot:writing:"
const guardWrite = `
local k = KEYS[1]
local prefix = ARGV[1]
local value = redis.call("GET", k)
local writing = value and string.sub(value,1,#prefix) == prefix
if ARGV[2] == "delete" then
  if not writing then redis.call("DEL", k) end
  return 1
end
if ARGV[2] == "begin" then
  if not writing then value = prefix end
  if not string.find(value, ARGV[3], 1, true) then
    redis.call("SET",k,value..ARGV[3],"EX",60)
  end
elseif writing then
  local i,j = string.find(value,ARGV[3],1,true)
  if i then
    value = string.sub(value,1,i-1)..string.sub(value,j+1)
    if value == prefix then redis.call("DEL",k)
    else redis.call("SET",k,value,"KEEPTTL") end
  end
else
  redis.call("DEL", k)
end
return 1`

var errChanging = errors.New("表缓存正在更新")

// guardKeys 按键执行脚本，兼容各个键分布于不同 Redis 槽位的情况。
func (r RedisCache) guardKeys(ctx context.Context, keys []string, action, id string) error {
	if len(keys) == 0 {
		return nil
	}
	pipe := r.client.Pipeline()
	for _, key := range keys {
		pipe.Eval(ctx, guardWrite, []string{r.prefix + TableKeyPrefix + key}, writingPrefix, action, id)
	}
	_, err := pipe.Exec(ctx)
	return err
}

// ProtectWrites 在装配准入仓储时启用。生成的提交后删除不能提前清除并发事务的标记。
func (t *Table) ProtectWrites() { t.guarded = true }

// GuardWrite 将鉴权所依赖的表缓存置为不可读，再执行提交。标记失败禁止提交，
// 释放失败保留拒绝状态并告警，不把已提交的写入误报为可重试的失败。
func (t *Table) GuardWrite(ctx context.Context, keys []string, commit func() error) error {
	if len(keys) == 0 {
		return commit()
	}
	store, ok := t.cache.(*RedisCache)
	if !ok || !t.guarded {
		return errors.New("鉴权表缓存缺少 Redis")
	}
	unique := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if strings.TrimSpace(key) == "" {
			return errInvalidKey
		}
		if !seen[key] {
			unique = append(unique, key)
			seen[key] = true
		}
	}
	id := "[" + uuid.NewString() + "]"
	start, cancel := context.WithTimeout(ctx, 2*time.Second)
	err := store.guardKeys(start, unique, "begin", id)
	cancel()
	if err != nil {
		t.record(ctx, "invalidate_error", 1)
		return err
	}
	defer func() {
		end, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer done()
		if e := store.guardKeys(end, unique, "end", id); e != nil {
			t.record(end, "invalidate_error", 1)
			t.log.WithContext(end).Errorw("msg", "鉴权表缓存等待标记到期", "error", e)
		}
	}()
	return commit()
}
