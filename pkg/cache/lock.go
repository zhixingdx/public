package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bsm/redislock"
	"github.com/redis/go-redis/v9"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
)

var (
	// ErrRedisUnavailable 表示当前服务未启用 Redis，无法执行分布式锁操作。
	ErrRedisUnavailable = errors.New("未配置 Redis 客户端，分布式锁不可用")
	// ErrLockNotObtained 表示目标分布式锁当前被其他实例持有。
	ErrLockNotObtained = errors.New("未获取到分布式锁")
)

// ReleaseFunc 幂等释放已获取的分布式锁（忽略锁已自然过期错误）。
type ReleaseFunc func()

// TryLock 使用原生 redislock 非阻塞尝试获取分布式锁，不重试；未获锁时返回 ErrLockNotObtained。
func TryLock(ctx context.Context, rdb redis.UniversalClient, key string, ttl time.Duration) (ReleaseFunc, error) {
	if rdb == nil {
		return nil, ErrRedisUnavailable
	}
	lock, err := redislock.New(rdb).Obtain(ctx, key, ttl, nil)
	if err != nil {
		if errors.Is(err, redislock.ErrNotObtained) {
			return nil, ErrLockNotObtained
		}
		return nil, err
	}
	return newIdempotentRelease(lock, ttl), nil
}

// ObtainLockWithWait 使用 redislock 原生 LinearBackoff 在等待窗口内退避抢锁，消除手写 sleep 轮询。
func ObtainLockWithWait(
	ctx context.Context,
	rdb redis.UniversalClient,
	key string,
	ttl, waitTimeout, retryInterval time.Duration,
	commonLang *lang.CommonLang,
) (ReleaseFunc, bool, error) {
	if rdb == nil {
		if commonLang != nil {
			return nil, false, fault.ErrorServiceUnavailable("%s", commonLang.GetDataErrorMsg(ctx))
		}
		return nil, false, fault.ErrorServiceUnavailable("LOCK_UNAVAILABLE")
	}
	if retryInterval <= 0 {
		retryInterval = 100 * time.Millisecond
	}
	waitCtx := ctx
	var cancel context.CancelFunc
	if waitTimeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, waitTimeout)
		defer cancel()
	}
	lock, err := redislock.New(rdb).Obtain(waitCtx, key, ttl, &redislock.Options{
		RetryStrategy: redislock.LinearBackoff(retryInterval),
	})
	if err != nil {
		if errors.Is(err, redislock.ErrNotObtained) || (waitTimeout > 0 && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil) {
			return nil, false, nil
		}
		if commonLang != nil {
			return nil, false, fault.ErrorInternalServerError("%s", commonLang.GetDataErrorMsg(ctx))
		}
		return nil, false, err
	}
	return newIdempotentRelease(lock, ttl), true, nil
}

// ObtainRenewableLock 获取分布式锁并启动后台看门狗按 ttl/3 周期自动调用原生 lock.Refresh 续租，
// 返回绑定锁有效期的派生 Context（续租失败时自动取消）与幂等释放函数。
func ObtainRenewableLock(
	ctx context.Context,
	rdb redis.UniversalClient,
	key string,
	ttl time.Duration,
	retryInterval time.Duration,
	refreshIntervals ...time.Duration,
) (context.Context, ReleaseFunc, error) {
	lockCtx, _, release, err := ObtainCheckedLock(ctx, rdb, key, ttl, retryInterval, refreshIntervals...)
	return lockCtx, release, err
}

// ObtainCheckedLock 返回绑定锁的上下文、主动续租检查和幂等释放函数。
// 提交前可主动检查本轮令牌，避免等到下一次定时续租才发现失锁。检查失败即停止本轮操作。
func ObtainCheckedLock(
	ctx context.Context,
	rdb redis.UniversalClient,
	key string,
	ttl time.Duration,
	retryInterval time.Duration,
	refreshIntervals ...time.Duration,
) (context.Context, func() error, ReleaseFunc, error) {
	if rdb == nil {
		return nil, nil, nil, ErrRedisUnavailable
	}
	var opts *redislock.Options
	if retryInterval > 0 {
		opts = &redislock.Options{
			RetryStrategy: redislock.LinearBackoff(retryInterval),
		}
	}
	lock, err := redislock.New(rdb).Obtain(ctx, key, ttl, opts)
	if err != nil {
		if errors.Is(err, redislock.ErrNotObtained) {
			return nil, nil, nil, ErrLockNotObtained
		}
		return nil, nil, nil, err
	}

	lockCtx, cancelLockCtx := context.WithCancelCause(ctx)
	stopRenew := make(chan struct{})
	doneRenew := make(chan struct{})
	interval := max(ttl/3, 50*time.Millisecond)
	if len(refreshIntervals) > 0 && refreshIntervals[0] > 0 && refreshIntervals[0] < ttl {
		interval = max(refreshIntervals[0], 20*time.Millisecond)
	}

	// 将主动检查、定时续租和释放串行化。失锁后不允许迟到的续租结果把本轮重新判为有效。
	var refreshMu sync.Mutex
	check := func() error {
		refreshMu.Lock()
		defer refreshMu.Unlock()
		if err := context.Cause(lockCtx); err != nil {
			return err
		}
		select {
		case <-stopRenew:
			return ErrLockNotObtained
		default:
		}
		refreshCtx, cancel := context.WithTimeout(lockCtx, max(ttl/2, 200*time.Millisecond))
		defer cancel()
		if err := lock.Refresh(refreshCtx, ttl, nil); err != nil {
			cancelLockCtx(fmt.Errorf("续租分布式锁失败: %w", err))
		}
		return context.Cause(lockCtx)
	}

	go func() {
		defer close(doneRenew)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopRenew:
				return
			case <-lockCtx.Done():
				return
			case <-ticker.C:
				if check() != nil {
					return
				}
			}
		}
	}()

	var once sync.Once
	baseRelease := newIdempotentRelease(lock, ttl)
	release := func() {
		once.Do(func() {
			close(stopRenew)
			<-doneRenew
			refreshMu.Lock()
			defer refreshMu.Unlock()
			baseRelease()
		})
	}
	return lockCtx, check, release, nil
}

func newIdempotentRelease(lock *redislock.Lock, ttl time.Duration) ReleaseFunc {
	var once sync.Once
	return func() {
		once.Do(func() {
			releaseTimeout := min(max(ttl/2, time.Second), 5*time.Second)
			releaseCtx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
			defer cancel()
			_ = lock.Release(releaseCtx)
		})
	}
}
