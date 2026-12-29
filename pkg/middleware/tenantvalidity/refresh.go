package tenantvalidity

import (
	"context"
	"errors"
	"hash/maphash"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	pb "github.com/zhixingdx/public/api/base/subscription/v1"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/tenanttoken"
	"golang.org/x/time/rate"
)

const (
	lookupTimeout = 3 * time.Second
	unavailable   = "SUBSCRIPTION_UNAVAILABLE"
	// 成功项和短暂拒绝分开限容，避免无效范围挤出已核实的租户。
	perShard         = 512
	negativePerShard = 64
)

type decision struct {
	result
	reason string
	until  time.Time
}

// usable 判定现有期限结果能否继续用于当前请求。
func (d decision) usable(now time.Time) bool {
	return now.Before(d.until) && (d.reason != "" || (d.claims.IssuedAt <= now.Unix() && now.Unix() < d.claims.ExpiresAt))
}

type flight struct {
	done chan struct{}
	decision
}

// 项目与策略由装配固定。不同渠道与租户独立加载，锁内只查表或登记在途任务。
type issueGroup struct {
	seed   maphash.Seed
	shards [32]issueShard
}
type issueShard struct {
	sync.Mutex
	active            map[scope]*flight
	allowed, rejected map[scope]decision
}

// newIssueGroup 初始化同范围签发合并所需的分片状态。
func newIssueGroup() *issueGroup {
	return &issueGroup{seed: maphash.MakeSeed()}
}

// shard 按请求键选取并发合并分片。
func (c *issueGroup) shard(k scope) *issueShard {
	return &c.shards[maphash.Comparable(c.seed, k)%uint64(len(c.shards))]
}

// 本地模式惰性过期，无定时器、后台续期或滑动延期。JWT 模式只合并正在进行的 RPC。
func (g *gate) refresh(ctx context.Context, s scope) (result, string) {
	if ctx.Err() != nil {
		return result{}, unavailable
	}
	part := g.calls.shard(s)
	part.Lock()
	if g.keys == nil {
		d, ok := part.allowed[s]
		if !ok {
			d, ok = part.rejected[s]
		}
		if ok {
			if d.usable(time.Now()) {
				part.Unlock()
				g.metrics.count("reused")
				return d.result, d.reason
			}
			delete(part.allowed, s)
			delete(part.rejected, s)
		}
	}
	f := part.active[s]
	if f == nil {
		// 仅观察模式对后台抽查采样。正式请求不在服务内按速率、在途数或等待人数限流。
		if g.observe && !g.device && !g.samples.Allow() {
			part.Unlock()
			g.metrics.count("sampled_out")
			return result{}, ""
		}
		if part.active == nil {
			part.active = make(map[scope]*flight)
		}
		// metadata 可能指向整个请求缓冲区，任务和本机状态只保留短字段。
		s = scope{strings.Clone(s.realm), strings.Clone(s.id)}
		f = &flight{done: make(chan struct{})}
		part.active[s] = f
		go g.fetch(part, s, f)
	} else {
		g.metrics.count("coalesced")
	}
	part.Unlock()
	if g.observe {
		return result{}, ""
	}
	select {
	case <-ctx.Done():
		return result{}, unavailable
	case <-f.done:
		if ctx.Err() != nil || !f.usable(time.Now()) {
			return result{}, unavailable
		}
		return f.result, f.reason
	}
}

// fetch 从订阅端获取当前租户的有效期结果。
func (g *gate) fetch(part *issueShard, s scope, f *flight) {
	start := time.Now()
	r, reason := g.issueOnce(s)
	now := time.Now()
	g.metrics.duration(now.Sub(start))
	d := decision{result: r, reason: reason}
	switch reason {
	case "":
		// 接受结果的最晚时刻同时受本机单调时间和订阅服务给出的绝对截止秒约束。
		// 从绝对截止秒减去请求已进入当前秒的部分，保留单调时间，防止回拨延长复用。
		lifetime := time.Duration(r.claims.ExpiresAt-r.claims.IssuedAt) * time.Second
		d.until = start.Add(min(lifetime, time.Unix(r.claims.ExpiresAt, 0).Sub(start)))
	case unavailable:
		d.until = now.Add(250 * time.Millisecond)
	default:
		d.until = now.Add(time.Second)
	}
	part.Lock()
	delete(part.active, s)
	if g.keys == nil && d.usable(time.Now()) {
		table, capacity := &part.allowed, perShard
		if reason != "" {
			table, capacity = &part.rejected, negativePerShard
		}
		if *table == nil {
			*table = make(map[scope]decision)
		}
		if len(*table) >= capacity {
			// 不扫描全表，不整片清空。淘汰只使该范围在下次访问时重新核实。
			for k := range *table {
				delete(*table, k)
				break
			}
			g.metrics.count("evicted")
		}
		(*table)[s] = d
	}
	f.decision = d
	part.Unlock()
	close(f.done)
	if g.observe && reason != "" {
		g.recordObservation(reason)
	}
}

// issueOnce 合并同一范围尚未完成的签发请求。
func (g *gate) issueOnce(s scope) (result, string) {
	// 等待者独立取消，共享任务使用全新上下文，不继承浏览器身份和调用方信息。
	call, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	call = meta.ForceInjectRealm(meta.ForceInjectTenantID(call, s.id), s.realm)
	g.metrics.count("issued")
	v, err := g.issue(call, s.realm)
	if err != nil || v == nil || call.Err() != nil {
		if errors.Is(call.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			g.metrics.count("timeout")
		}
		return result{}, unavailable
	}
	return g.validate(s, v, time.Now().Unix())
}

// validate 核对订阅响应的状态、期限和调用范围。
func (g *gate) validate(s scope, v *pb.IssueTenantValidityResponse, now int64) (result, string) {
	if v.Project != g.project || v.Realm != s.realm || v.TenantId != s.id || v.Revision < 0 {
		return result{}, unavailable
	}
	// TTL 和签发协议采用整秒。拒绝越界或带额外精度的时间，不能经截断延长授权。
	if !v.CheckedAt.IsValid() || v.CheckedAt.Nanos != 0 {
		return result{}, unavailable
	}
	checked := v.CheckedAt.Seconds
	var end int64
	if v.EndExclusive != nil {
		if !v.EndExclusive.IsValid() || v.EndExclusive.Nanos != 0 || v.EndExclusive.Seconds <= 0 {
			return result{}, unavailable
		}
		end = v.EndExclusive.Seconds
	}
	// 只接受本轮核实的结果。核实方也会合并在途请求，起点可能早于本机调用。
	if checked <= 0 || checked > now || now-checked > int64(lookupTimeout/time.Second)+1 {
		return result{}, unavailable
	}
	switch v.State {
	case "ACTIVE":
		if end <= now {
			return result{}, unavailable
		}
	case "EXEMPT":
		if end != 0 {
			return result{}, unavailable
		}
	case "REQUIRED", "TERMINATED", "EXPIRED", "NOT_STARTED", "DENIED":
		if v.Token != "" {
			return result{}, unavailable
		}
		return result{}, "SUBSCRIPTION_" + v.State
	default:
		return result{}, unavailable
	}
	if g.keys != nil {
		c, err := g.keys.Verify(v.Token, g.project, s.realm, s.id, now)
		if err != nil || c.IssuedAt != checked || c.ExpiresAt-c.IssuedAt > g.ttl() || c.Revision != uint64(v.Revision) || (end != 0 && c.ExpiresAt > end) {
			return result{}, unavailable
		}
		return result{c, v.Token}, ""
	}
	if v.Token != "" {
		return result{}, unavailable
	}
	// 随机值只负责错开本地再次查询的时刻，不得推迟真实业务截止，也不参与签名。
	seconds := int64(5)
	if !g.device {
		ttl := g.ttl()
		jitter := ttl / 10
		seconds = ttl - jitter + rand.Int64N(2*jitter+1)
	}
	until := checked + seconds
	if end != 0 {
		until = min(until, end)
	}
	if until <= now {
		return result{}, unavailable
	}
	return result{claims: tenanttoken.Claims{IssuedAt: checked, ExpiresAt: until, Revision: uint64(v.Revision)}}, ""
}

var observationLog = rate.NewLimiter(1, 5)

// recordObservation 将诊断原因记入受限的观测指标。
func (g *gate) recordObservation(reason string) {
	g.metrics.count("observed_rejection")
	if observationLog.Allow() {
		slog.Warn("观察到租户服务准入拒绝", "reason", reason)
	}
}
