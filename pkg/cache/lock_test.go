package cache_test

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/pkg/cache"
)

type fakeLockRedisHook struct {
	failRefresh atomic.Bool
	refreshes   atomic.Int32
}

func (h *fakeLockRedisHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

func (h *fakeLockRedisHook) ProcessHook(_ redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		switch strings.ToLower(cmd.Name()) {
		case "set":
			if statusCmd, ok := cmd.(*redis.StatusCmd); ok {
				statusCmd.SetVal("OK")
				return nil
			}
			if boolCmd, ok := cmd.(*redis.BoolCmd); ok {
				boolCmd.SetVal(true)
				return nil
			}
		case "eval", "evalsha":
			// redislock v0.10.0 参数长度：Obtain=7（含 tokenLen+ttl），Refresh=6（含 ttl），Release=5
			if len(cmd.Args()) == 6 {
				h.refreshes.Add(1)
				if h.failRefresh.Load() {
					cmd.SetErr(redis.Nil)
					return redis.Nil
				}
			}
			if raw, ok := cmd.(*redis.Cmd); ok {
				raw.SetVal(int64(1))
				return nil
			}
		}
		return nil
	}
}

func (h *fakeLockRedisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func newHookedRedisClient(t *testing.T, hook redis.Hook) *redis.Client {
	t.Helper()
	cli := redis.NewClient(&redis.Options{Addr: "127.0.0.1:0"})
	cli.AddHook(hook)
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

func TestNilRedisLockFailsSafelyWithoutPanic(t *testing.T) {
	_, err := cache.TryLock(context.Background(), nil, "k1", time.Second)
	require.ErrorIs(t, err, cache.ErrRedisUnavailable)

	_, ok, err := cache.ObtainLockWithWait(context.Background(), nil, "k1", time.Second, 100*time.Millisecond, 20*time.Millisecond, nil)
	require.False(t, ok)
	require.Error(t, err)

	_, _, err = cache.ObtainRenewableLock(context.Background(), nil, "k1", time.Second, 0)
	require.ErrorIs(t, err, cache.ErrRedisUnavailable)
}

func TestObtainRenewableLockNormalReleasePreservesContext(t *testing.T) {
	hook := &fakeLockRedisHook{}
	cli := newHookedRedisClient(t, hook)

	lockCtx, release, err := cache.ObtainRenewableLock(context.Background(), cli, "lock:normal", 150*time.Millisecond, 0)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return hook.refreshes.Load() >= 1
	}, time.Second, 10*time.Millisecond)

	// 正常主动释放锁不得将操作上下文标记为已取消，避免 defer 释放后检查 context.Cause 误判为续租失效。
	release()
	require.NoError(t, lockCtx.Err())
	require.NoError(t, context.Cause(lockCtx))
}

func TestObtainRenewableLockRefreshFailureCancelsWithCause(t *testing.T) {
	hook := &fakeLockRedisHook{}
	hook.failRefresh.Store(true)
	cli := newHookedRedisClient(t, hook)

	lockCtx, release, err := cache.ObtainRenewableLock(context.Background(), cli, "lock:refresh-fail", 150*time.Millisecond, 0)
	require.NoError(t, err)
	defer release()

	select {
	case <-lockCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("续租失败后未及时取消 lockCtx")
	}
	require.ErrorIs(t, lockCtx.Err(), context.Canceled)
	require.ErrorContains(t, context.Cause(lockCtx), "续租分布式锁失败")
}
