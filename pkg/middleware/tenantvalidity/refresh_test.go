package tenantvalidity

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	pb "github.com/zhixingdx/public/api/base/subscription/v1"
	"github.com/zhixingdx/public/api/config"
	"golang.org/x/time/rate"
)

func TestObservationDoesNotWaitOrLeak(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		g := &gate{observe: true, samples: rate.NewLimiter(5, 5), calls: newIssueGroup(), issue: func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
			calls.Add(1)
			time.Sleep(2 * time.Second)
			return &pb.IssueTenantValidityReply{State: "DENIED", TenantID: "unit", Realm: "default", CheckedAt: time.Now().Unix()}, nil
		}}
		srv := handler(g, "header")
		start := time.Now()
		for range 40 {
			w := request(srv, "unit", "", nil)
			require.Equal(t, 200, w.Code)
			require.Empty(t, w.Header().Get(Header))
			require.Empty(t, w.Header().Get("Checked"))
		}
		synctest.Wait()
		require.Equal(t, time.Duration(0), time.Since(start))
		require.Equal(t, int32(1), calls.Load())
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Equal(t, 200, request(srv, "unit", "", nil).Code)
		require.Equal(t, int32(1), calls.Load())
		for i := range 20 {
			require.Equal(t, 200, request(srv, strconv.Itoa(i+1), "", nil).Code)
		}
		synctest.Wait()
		require.Equal(t, int32(6), calls.Load())
		time.Sleep(2 * time.Second)
		synctest.Wait()
	})
}

func TestRefreshConcurrencyAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		g := &gate{calls: newIssueGroup(), issue: func(ctx context.Context, _ string) (*pb.IssueTenantValidityReply, error) {
			n.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		var wg sync.WaitGroup
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		const tenants = 1024
		for i := range tenants {
			wg.Go(func() {
				_, reason := g.refresh(ctx, scope{"default", strconv.Itoa(i + 1)})
				if reason != unavailable {
					t.Error(reason)
				}
			})
		}
		synctest.Wait()
		cancel()
		wg.Wait()
		start := time.Now()
		require.Equal(t, int32(tenants), n.Load())
		_, reason := g.refresh(t.Context(), scope{"default", "1"})
		require.Equal(t, unavailable, reason)
		require.Equal(t, 3*time.Second, time.Since(start))
		synctest.Wait()
		require.Equal(t, int32(tenants), n.Load())
		for i := range g.calls.shards {
			require.Empty(t, g.calls.shards[i].active)
		}
	})
}

func TestDeviceCheckerBoundaries(t *testing.T) {
	_, _, err := NewChecker(&config.Config{}, nil)
	require.ErrorContains(t, err, "project")
	off, closeConn, err := NewChecker(&config.Config{TenantValidity: &config.TenantValidity{Disabled: true}}, nil)
	require.NoError(t, err)
	defer closeConn()
	require.NoError(t, off.CheckResolved(t.Context(), "", nil))
	synctest.Test(t, func(t *testing.T) {
		g := &gate{calls: newIssueGroup(), issue: func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
			return &pb.IssueTenantValidityReply{State: "EXPIRED", TenantID: "unit", Realm: "default", CheckedAt: time.Now().Unix()}, nil
		}}
		c := &Checker{g: g}
		require.Equal(t, "TENANT_CONTEXT_INVALID", c.check(t.Context(), "0", nil))
		require.Equal(t, "SUBSCRIPTION_DENIED", c.check(t.Context(), "unit", func(context.Context) (string, error) { return "", nil }))
		require.Equal(t, unavailable, c.check(t.Context(), "unit", func(ctx context.Context) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}))
		type key struct{}
		ctx := context.WithValue(t.Context(), key{}, "user")
		resolve := func(call context.Context) (string, error) {
			if call.Value(key{}) != nil {
				t.Error("继承了请求数据")
			}
			return "default", nil
		}
		require.Equal(t, "SUBSCRIPTION_EXPIRED", c.check(ctx, "unit", resolve))
		c.g = &gate{observe: true, device: true, samples: rate.NewLimiter(5, 5), calls: newIssueGroup(), issue: g.issue}
		require.NoError(t, c.CheckResolved(ctx, "unit", resolve))
		synctest.Wait()
	})
}

// 两种模式都不允许命中延长有效期。提前终止的传播窗口只覆盖已取得的状态或票。
func TestTerminationAndOutage(t *testing.T) {
	signer, keys := keyPair(t)
	for _, mode := range []string{"local", "jwt"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := scope{"default", "unit"}
				state, calls := "ACTIVE", 0
				g := localGate(func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
					calls++
					v := localReply(k, time.Now().Unix())
					v.State = state
					if state == "DOWN" {
						return nil, context.DeadlineExceeded
					}
					if state == "TERMINATED" {
						v.EndExclusive, v.Revision = 0, 0
					} else if mode == "jwt" {
						var err error
						v.Token, err = signer.Sign("demo", k.realm, k.id, v.CheckedAt, v.EndExclusive, 1, 0)
						return v, err
					}
					return v, nil
				})
				if mode == "jwt" {
					g.keys = keys
				}
				first, why := g.resolve(t.Context(), k, "")
				require.Empty(t, why)
				state = "TERMINATED"
				if mode == "jwt" {
					require.NotEmpty(t, first.token)
					require.Equal(t, int64(600), first.claims.ExpiresAt-first.claims.IssuedAt)
					// 未持票的其他访客必须立即看到权威状态，不复用已完成的签发或拒绝。
					for range 2 {
						_, why = g.resolve(t.Context(), k, "")
						require.Equal(t, "SUBSCRIPTION_TERMINATED", why)
					}
					require.Equal(t, 3, calls)
				} else {
					require.Empty(t, first.token)
					_, why = g.resolve(t.Context(), k, "")
					require.Empty(t, why)
					require.Equal(t, 1, calls)
				}
				state = "DOWN"
				time.Sleep(time.Until(time.Unix(first.claims.ExpiresAt, 0)) - time.Millisecond)
				got, why := g.resolve(t.Context(), k, first.token)
				require.Empty(t, why)
				require.Equal(t, first.claims, got.claims)
				time.Sleep(time.Millisecond)
				before := calls
				for range 2 {
					_, why = g.resolve(t.Context(), k, first.token)
					require.Equal(t, unavailable, why)
				}
				if mode == "jwt" {
					require.Equal(t, before+2, calls)
					part := g.calls.shard(k)
					require.Empty(t, part.allowed)
					require.Empty(t, part.rejected)
					require.Empty(t, part.active)
				} else {
					require.Equal(t, before+1, calls)
					time.Sleep(250 * time.Millisecond)
				}
				state = "TERMINATED"
				_, why = g.resolve(t.Context(), k, first.token)
				require.Equal(t, "SUBSCRIPTION_TERMINATED", why)
			})
		})
	}
}

// 超过原单户等待阈值的请求仍共用一次核验。部分请求取消不能使其他请求重查或失败。
func TestConcurrentWaitersShareOneLookup(t *testing.T) {
	signer, keys := keyPair(t)
	for _, mode := range []string{"local", "jwt"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := scope{"default", "unit"}
				var calls atomic.Int32
				g := localGate(func(context.Context, string) (*pb.IssueTenantValidityReply, error) {
					calls.Add(1)
					v := localReply(k, time.Now().Unix())
					time.Sleep(500 * time.Millisecond)
					if mode == "jwt" {
						var err error
						v.Token, err = signer.Sign("demo", k.realm, k.id, v.CheckedAt, v.EndExclusive, 1, 0)
						return v, err
					}
					return v, nil
				})
				if mode == "jwt" {
					g.keys = keys
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var wg sync.WaitGroup
				var passed, canceled atomic.Int32
				for i := range 5000 {
					wg.Go(func() {
						call := t.Context()
						if i%10 == 0 {
							call = ctx
						}
						r, why := g.resolve(call, k, "")
						if i%10 == 0 && why == unavailable {
							canceled.Add(1)
						} else if why == "" && r.claims.Revision == 1 && (r.token != "") == (mode == "jwt") {
							passed.Add(1)
						}
					})
				}
				synctest.Wait()
				require.Equal(t, int32(1), calls.Load())
				require.Zero(t, passed.Load()+canceled.Load())
				cancel()
				wg.Wait()
				require.Equal(t, int32(500), canceled.Load())
				require.Equal(t, int32(4500), passed.Load())
				require.Equal(t, int32(1), calls.Load())
				require.Empty(t, g.calls.shard(k).active)
			})
		})
	}
}
