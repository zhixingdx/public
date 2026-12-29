package cache

import (
	"context"
	"errors"
	"sync"
	"time"
)

// 每个请求仅等待自己申请的键，同一批中尚未被其他请求领取的键仍用一次批量查询。
type loadKey struct{ key, token string }
type flights struct {
	mu     sync.Mutex
	active map[loadKey]*flight
}
type flight struct {
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	keys    []loadKey
	waiters int
	result  map[string]string
	err     error
}

// 单条查无记录时，将错误原样返回给单条请求，合并的批量请求仍可处理其他键。
type individuallyAbsent struct{ error }

type loader func(context.Context, []loadKey) (map[string]string, error)

func (g *flights) run(ctx context.Context, timeout time.Duration, keys []loadKey, single bool, load loader) (map[string]string, error) {
	g.mu.Lock()
	if g.active == nil {
		g.active = make(map[loadKey]*flight)
	}
	jobs := make([]*flight, len(keys))
	var owned *flight
	for i, key := range keys {
		job := g.active[key]
		if job == nil || job.ctx.Err() != nil {
			if owned == nil {
				loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
				owned = &flight{ctx: loadCtx, cancel: cancel, done: make(chan struct{})}
			}
			job = owned
			job.keys = append(job.keys, key)
			g.active[key] = job
		}
		job.waiters++
		jobs[i] = job
	}
	g.mu.Unlock()
	defer g.leave(jobs)
	if owned != nil {
		go owned.start(load)
	}
	results := make(map[string]string, len(keys))
	for i, job := range jobs {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-job.ctx.Done():
			return nil, job.ctx.Err()
		case <-job.done:
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := job.ctx.Err(); err != nil {
			return nil, err
		}
		if job.err != nil {
			if missing, ok := errors.AsType[individuallyAbsent](job.err); ok {
				if single {
					return nil, missing.error
				}
				continue
			}
			return nil, job.err
		}
		key := keys[i].key
		if value, ok := job.result[key]; ok {
			results[key] = value
		}
	}
	return results, nil
}

func (job *flight) start(load loader) {
	defer func() {
		if recover() != nil {
			job.err = errors.New("表缓存回源异常")
		}
		close(job.done)
	}()
	job.result, job.err = load(job.ctx, job.keys)
}

// 先移除再取消。后续请求可立即发起新查询，已退出的请求也不会清理其他批次。
func (g *flights) leave(jobs []*flight) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, job := range jobs {
		job.waiters--
		if job.waiters > 0 {
			continue
		}
		for _, key := range job.keys {
			if g.active[key] == job {
				delete(g.active, key)
			}
		}
		job.cancel()
	}
}
