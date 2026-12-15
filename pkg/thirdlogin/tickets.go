package thirdlogin

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisTickets 每个服务使用独立前缀。Redis 不可用时拒绝授权，不降级为进程内状态。
type RedisTickets struct {
	Redis  redis.UniversalClient
	Prefix string
}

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
func (s RedisTickets) TakeEphemeralTicket(ctx context.Context, key string) (string, error) {
	if s.Redis == nil || s.Prefix == "" {
		return "", ErrState
	}
	return s.Redis.GetDel(ctx, s.Prefix+key).Result()
}
