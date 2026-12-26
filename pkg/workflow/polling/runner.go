// Package polling 在一次 Activity 内调度一批按租户分组的任务。
// 候选、游标、领取和幂等回执仍由业务持久化，明细不跨越 Activity 边界。
package polling

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zhixingdx/public/pkg/middleware/meta"
	"go.opentelemetry.io/otel/trace"
)

// Options 限制一次 Activity 的工作量。并发上限不跨 Worker 或服务共享。
type Options struct {
	BatchSize   int
	Concurrency int
	PerTenant   int
	ItemTimeout time.Duration
}

// Item 的租户和渠道必须由可信数据源查得。Key 是租户内的稳定幂等键。
type Item[T any] struct {
	TenantID, Realm, Key string
	Value                T
}

// Source 每轮新建。List 在截断前保证租户公平，按稳定键分页。
// Process 须遵循取消信号，并以数据库领取和回执防重。失败项需在后续轮次可重新发现。
// Advance 可选，仅在整批处理结束后推进扫描位置，不代表所有任务均已完成。
type Source[T any] struct {
	List    func(context.Context, int) ([]Item[T], error)
	Process func(context.Context, T) error
	Advance func(context.Context) error
}

type Summary struct {
	Completed, Failed, Duplicates int
}

var (
	ErrOptions = errors.New("轮询参数越界或缺少回调")
	ErrSource  = errors.New("读取轮询候选失败或结果超量")
	ErrItems   = errors.New("本轮有未完成项")
	ErrAdvance = errors.New("保存轮询游标失败")
)

// 仅传递取消、截止时间和追踪标识。原请求、授权、代理身份、baggage 及两端 metadata
// 都不能带入另一个租户。Activity 的心跳单独使用原始上下文。
type cleanContext struct{ context.Context }

func (cleanContext) Value(any) any { return nil }

func clean(ctx context.Context) context.Context {
	return trace.ContextWithSpanContext(cleanContext{ctx}, trace.SpanContextFromContext(ctx))
}

func validScope(tenant, realm string) bool {
	normalized, err := meta.NormalizeRealm(realm)
	return meta.ValidTenantID(tenant) && tenant != "0" && !strings.HasPrefix(tenant, "r:") && err == nil && realm == normalized
}

// TenantContext 只允许注入已经核验的资源租户和渠道。调用方服务身份由出站中间件补充。
func TenantContext(ctx context.Context, tenant, realm string) (context.Context, error) {
	if !validScope(tenant, realm) {
		return nil, errors.New("无效的轮询执行范围")
	}
	return meta.ForceInjectRealm(meta.ForceInjectTenantID(clean(ctx), tenant), realm), nil
}

type group[T any] struct {
	items   []Item[T]
	running int
}

// Run 有界执行一轮。每次从上次派发的下一组开始找可用租户，慢租户不阻塞其它组。
// 只返回计数和稳定错误，禁止把业务对象、请求头或供应商错误写入 Temporal 历史。
func Run[T any](parent context.Context, opt Options, source Source[T]) (Summary, error) {
	var stats Summary
	if opt.BatchSize < 1 || opt.BatchSize > 1000 || opt.Concurrency < 1 || opt.Concurrency > 64 || opt.PerTenant < 1 ||
		opt.PerTenant > opt.Concurrency || opt.ItemTimeout <= 0 || opt.ItemTimeout > roundTimeout || source.List == nil || source.Process == nil {
		return stats, ErrOptions
	}
	ctx, cancel := context.WithTimeout(clean(parent), roundTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	items, err := source.List(ctx, opt.BatchSize)
	if ctx.Err() != nil {
		return stats, ctx.Err()
	}
	if err != nil || len(items) > opt.BatchSize {
		return stats, ErrSource
	}

	type key struct{ tenant, id string }
	seen := make(map[key]string, len(items))
	index := make(map[string]int)
	var groups []group[T]
	for _, item := range items {
		if !validScope(item.TenantID, item.Realm) || item.Key == "" || len(item.Key) > 256 {
			stats.Failed++
			continue
		}
		k := key{item.TenantID, item.Key}
		if realm, ok := seen[k]; ok {
			if realm != item.Realm {
				return stats, ErrSource
			}
			stats.Duplicates++
			continue
		}
		seen[k] = item.Realm
		n, ok := index[item.TenantID]
		if !ok {
			n = len(groups)
			groups = append(groups, group[T]{})
			index[item.TenantID] = n
		}
		groups[n].items = append(groups[n].items, item)
	}
	type result struct {
		group int
		ok    bool
	}
	done := make(chan result, opt.Concurrency)
	running, next := 0, 0
	for {
		for running < opt.Concurrency && ctx.Err() == nil {
			chosen := -1
			for range groups {
				i := next
				next = (next + 1) % len(groups)
				if len(groups[i].items) > 0 && groups[i].running < opt.PerTenant {
					chosen = i
					break
				}
			}
			if chosen < 0 {
				break
			}
			g := &groups[chosen]
			item := g.items[0]
			g.items = g.items[1:]
			g.running++
			running++
			go func() {
				done <- result{chosen, process(ctx, opt.ItemTimeout, item, source.Process)}
			}()
		}
		if running == 0 {
			break
		}
		r := <-done
		running--
		groups[r.group].running--
		if r.ok {
			stats.Completed++
		} else {
			stats.Failed++
		}
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	if source.Advance != nil && source.Advance(ctx) != nil {
		return stats, ErrAdvance
	}
	if stats.Failed > 0 {
		return stats, ErrItems
	}
	return stats, nil
}

func process[T any](parent context.Context, timeout time.Duration, item Item[T], fn func(context.Context, T) error) (ok bool) {
	// 子 goroutine 中的 panic 不经过 Temporal 的 Activity 恢复器。单条异常隔离，不能打崩 Pod。
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	scoped, err := TenantContext(parent, item.TenantID, item.Realm)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(scoped, timeout)
	defer cancel()
	return ctx.Err() == nil && fn(ctx, item.Value) == nil && ctx.Err() == nil
}
