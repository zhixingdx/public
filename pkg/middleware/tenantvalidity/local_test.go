package tenantvalidity

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	pb "github.com/zhixingdx/public/api/base/subscription/v1"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
)

func localReply(k scope, at int64) *pb.IssueTenantValidityReply {
	return &pb.IssueTenantValidityReply{Project: "demo", Realm: k.realm, TenantID: k.id, State: "ACTIVE", CheckedAt: at, EndExclusive: at + 86400, Revision: 1}
}

func localGate(issue issuer) *gate {
	return &gate{project: "demo", calls: newIssueGroup(), issue: issue}
}

// 同一份拒绝结果只复用原因。每个请求按自己的语言和当前服务的公共语言包翻译。
func TestLocalRejectionLocalizedPerRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		g := localGate(func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
			calls.Add(1)
			return &pb.IssueTenantValidityReply{Project: "demo", TenantID: "unit", Realm: realm, State: "EXPIRED", CheckedAt: time.Now().Unix()}, nil
		})
		g.common = lang.NewCommonLang(map[string]*config.Lang{
			"es": {Messages: []*config.LangMessage{{Id: "subscription_expired", Other: "El servicio ha caducado."}}},
		}, nil)
		srv := handler(g, "local")
		for _, tc := range []struct{ accept, want string }{
			{"", "单位服务已到期，请联系管理员"},
			{"zh-CN", "单位服务已到期，请联系管理员"},
			{"zh-Hant", "單位服務已到期，請聯絡管理員"},
			{"zh-TW", "單位服務已到期，請聯絡管理員"},
			{"zh-HK", "單位服務已到期，請聯絡管理員"},
			{"en", "Service expired. Please contact your administrator."},
			{"en;q=0.2, ru-RU;q=0.9", "Срок обслуживания истёк. Обратитесь к администратору"},
			{"fr", "Le service a expiré. Contactez votre administrateur."},
			{"es", "El servicio ha caducado."},
		} {
			r := httptest.NewRequest("GET", "/test", nil)
			r.Header.Set(meta.TenantIDHeader, "unit")
			r.Header.Set("Accept-Language", tc.accept)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			require.Equal(t, http.StatusForbidden, w.Code)
			require.Empty(t, w.Header().Get("Checked"))
			var body struct{ Reason, Message string }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, "SUBSCRIPTION_EXPIRED", body.Reason)
			require.Equal(t, tc.want, body.Message, tc.accept)
		}
		require.Equal(t, int32(1), calls.Load())
	})
}

func TestLocalNoCredentialAndHardCutoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := 0
		start := time.Now()
		g := localGate(func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
			n++
			id, err := meta.GetTenantID(ctx)
			v := localReply(scope{realm, id}, time.Now().Unix())
			switch n {
			case 1:
				v.EndExclusive = start.Unix() + 120
			case 2:
				v.State = "EXPIRED"
				v.EndExclusive = 0
			case 3:
				return nil, context.DeadlineExceeded
			}
			return v, err
		})
		srv := handler(g, "cookie")
		check := func(want int) {
			req := httptest.NewRequest(http.MethodGet, "http://localhost/test", nil)
			req.Header.Set(meta.TenantIDHeader, "a")
			req.Header.Add(Header, "forged")
			req.Header.Add(Header, "another")
			req.AddCookie(&http.Cookie{Name: "__Host-oipivot-tv-other", Value: "wrong"})
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, req)
			require.Equal(t, want, w.Code, w.Body.String())
			require.Empty(t, w.Header().Values(Header))
			require.Empty(t, w.Header().Values("Set-Cookie"))
		}
		check(200)
		time.Sleep(119 * time.Second)
		for range 100 {
			check(200)
		}
		require.Equal(t, 1, n)
		time.Sleep(time.Second)
		check(403)
		check(403)
		require.Equal(t, 2, n)
		time.Sleep(time.Second)
		check(503)
		check(503)
		require.Equal(t, 3, n)
		time.Sleep(250 * time.Millisecond)
		check(200)
		require.Equal(t, 4, n)
		// 即使完全空闲，也不能自行续期。
		time.Sleep(time.Hour)
		require.Equal(t, 4, n)
		check(200)
		require.Equal(t, 5, n)
	})
}

func TestLocalSingleFlightAndTenantIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		g := localGate(func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
			n.Add(1)
			id, err := meta.GetTenantID(ctx)
			v := localReply(scope{realm, id}, time.Now().Unix())
			if id != "unit" || realm != "default" {
				v.State = "DENIED"
				v.EndExclusive = 0
			}
			time.Sleep(20 * time.Millisecond)
			return v, err
		})
		k := scope{"default", "unit"}
		var wg sync.WaitGroup
		for range 1000 {
			wg.Go(func() {
				r, reason := g.resolve(t.Context(), k, "untrusted")
				if reason != "" || r.token != "" || r.claims.Revision != 1 {
					t.Errorf("invalid shared decision %s", reason)
				}
			})
		}
		wg.Wait()
		require.Equal(t, int32(1), n.Load())
		for _, wrong := range []scope{{"other", "unit"}, {"default", "two"}} {
			_, reason := g.resolve(t.Context(), wrong, "")
			require.Equal(t, "SUBSCRIPTION_DENIED", reason)
		}
		require.Equal(t, int32(3), n.Load())
		r, why := g.resolve(t.Context(), k, "")
		require.Empty(t, why)
		// 原到期秒前不得延长或提前查询，到点仅触发一次。
		time.Sleep(time.Until(time.Unix(r.claims.ExpiresAt, 0)) - time.Millisecond)
		r2, why := g.resolve(t.Context(), k, "")
		require.Empty(t, why)
		require.Equal(t, r, r2)
		time.Sleep(time.Millisecond)
		_, why = g.resolve(t.Context(), k, "")
		require.Empty(t, why)
		require.Equal(t, int32(4), n.Load())
	})
}

func TestLocalJitterAndResponseBinding(t *testing.T) {
	g := localGate(nil)
	k := scope{"default", "unit"}
	now := int64(1234)
	spans := map[int64]bool{}
	v := localReply(k, now)
	for range 1024 {
		r, why := g.validate(k, v, now)
		require.Empty(t, why)
		span := r.claims.ExpiresAt - now
		require.GreaterOrEqual(t, span, int64(540))
		require.LessOrEqual(t, span, int64(660))
		spans[span] = true
	}
	require.Greater(t, len(spans), 1)
	g.ttlSeconds = 120
	for range 256 {
		r, why := g.validate(k, v, now)
		require.Empty(t, why)
		require.GreaterOrEqual(t, r.claims.ExpiresAt-now, int64(108))
		require.LessOrEqual(t, r.claims.ExpiresAt-now, int64(132))
	}
	for _, change := range []func(*pb.IssueTenantValidityReply){
		func(v *pb.IssueTenantValidityReply) { v.Project = "other" },
		func(v *pb.IssueTenantValidityReply) { v.Realm = "other" },
		func(v *pb.IssueTenantValidityReply) { v.TenantID = "other" },
		func(v *pb.IssueTenantValidityReply) { v.CheckedAt = now + 2 },
		func(v *pb.IssueTenantValidityReply) { v.CheckedAt = 0 },
		func(v *pb.IssueTenantValidityReply) { v.CheckedAt = now - 5 },
		func(v *pb.IssueTenantValidityReply) { v.EndExclusive = now },
		func(v *pb.IssueTenantValidityReply) { v.State = "UNKNOWN" },
		func(v *pb.IssueTenantValidityReply) { v.State = "EXEMPT" },
		func(v *pb.IssueTenantValidityReply) { v.Token = "unexpected" },
		func(v *pb.IssueTenantValidityReply) { v.Revision = -1 },
	} {
		v := localReply(k, now)
		change(v)
		_, why := g.validate(k, v, now)
		require.Equal(t, unavailable, why)
	}
	v.State = "EXEMPT"
	v.EndExclusive = 0
	g.device = true
	r, why := g.validate(k, v, now)
	require.Empty(t, why)
	require.Equal(t, now+5, r.claims.ExpiresAt)
}

func TestLocalLifecycle(t *testing.T) {
	c := &config.Config{Services: map[string]string{"base-subscription": "localhost:10011"}, Project: "demo"}
	a, closeA, err := newGate(c, "portal", nil)
	require.NoError(t, err)
	defer closeA()
	b, closeB, err := newGate(c, "manage", nil)
	require.NoError(t, err)
	defer closeB()
	require.Same(t, a.calls, b.calls)
	require.Nil(t, a.keys)
	device, stop, err := newGate(c, "device", nil)
	require.NoError(t, err)
	defer stop()
	require.NotSame(t, a.calls, device.calls)
	require.True(t, device.device)
	closeA()
	closeB()
	next, release, err := newGate(c, "manage", nil)
	require.NoError(t, err)
	defer release()
	require.NotSame(t, a.calls, next.calls)
}

func TestLocalCapacity(t *testing.T) {
	g := localGate(func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
		id, err := meta.GetTenantID(ctx)
		return localReply(scope{realm, id}, time.Now().Unix()), err
	})
	for i := range 18000 {
		_, reason := g.refresh(t.Context(), scope{"default", fmt.Sprint(i + 1)})
		if reason != "" {
			t.Fatal(reason)
		}
	}
	for i := range g.calls.shards {
		p := &g.calls.shards[i]
		require.LessOrEqual(t, len(p.allowed), perShard)
		require.Empty(t, p.active)
	}
}

func BenchmarkLocalValidity(b *testing.B) {
	g := localGate(func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
		return localReply(scope{realm, "unit"}, time.Now().Unix()), nil
	})
	k := scope{"default", "unit"}
	_, reason := g.refresh(b.Context(), k)
	require.Empty(b, reason)
	b.ReportAllocs()
	for b.Loop() {
		if _, reason := g.resolve(b.Context(), k, ""); reason != "" {
			b.Fatal(reason)
		}
	}
}

func TestLocalContinuityOnlyAfterExpiry(t *testing.T) {
	const operation = pb.OperationBaseSubscriptionPortalPlusCurrentTerm
	for _, state := range []string{"EXPIRED", "TERMINATED", "DENIED", "NOT_STARTED", "REQUIRED", "UNKNOWN"} {
		t.Run(state, func(t *testing.T) {
			for _, entry := range []string{operation, operation + "Extra", ""} {
				g := localGate(func(_ context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
					return &pb.IssueTenantValidityReply{Project: "demo", TenantID: "unit", Realm: realm, State: state, CheckedAt: time.Now().Unix()}, nil
				})
				g.afterExpiry = []string{entry}
				srv := handler(g, "local")
				w := request(srv, "unit", "", nil)
				if state == "EXPIRED" && entry == operation {
					require.Equal(t, http.StatusOK, w.Code)
				} else {
					require.GreaterOrEqual(t, w.Code, 400)
				}
				require.Empty(t, w.Header().Get("Checked"))
				require.Empty(t, w.Header().Get(Header))
				require.GreaterOrEqual(t, request(srv, "", "", nil).Code, 400)
			}
		})
	}
}
