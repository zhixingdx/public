package thirdlogin

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisTickets 每个服务使用独立前缀。Redis 不可用时拒绝授权，不降级为进程内状态。
type RedisTickets struct {
	Redis  redis.UniversalClient
	Prefix string
}

// PutEphemeralTicket 暂存限定范围和存活期的联合身份票据。
func (s RedisTickets) PutEphemeralTicket(ctx context.Context, key, value string, ttl time.Duration) error {
	if s.Redis == nil || s.Prefix == "" {
		return ErrState
	}
	ok, err := s.Redis.SetNX(ctx, s.Prefix+key, value, ttl).Result()
	if err != nil {
		return err
	}
	if !ok {
		return ErrState
	}
	return nil
}

// TakeEphemeralTicket 从存储中一次性取走指定登录票据。
func (s RedisTickets) TakeEphemeralTicket(ctx context.Context, key string) (string, error) {
	if s.Redis == nil || s.Prefix == "" {
		return "", ErrState
	}
	// 只有键缺失代表票据失效。连接故障需要由调用方按服务不可用处理。
	value, err := s.Redis.GetDel(ctx, s.Prefix+key).Result()
	if errors.Is(err, redis.Nil) {
		return "", ErrState
	}
	return value, err
}
