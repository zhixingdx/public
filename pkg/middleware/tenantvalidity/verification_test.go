package tenantvalidity

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/pkg/tenanttoken"
)

func TestRepeatedVerification(t *testing.T) {
	s, v := keyPair(t)
	raw, err := s.Sign("demo", "edu", "a", 100, 200, 2, 0)
	require.NoError(t, err)
	c, err := v.Verify(raw, "demo", "edu", "a", 100)
	require.NoError(t, err)
	// 每次都需隔离项目、渠道、单位、时间与公钥，不能把失效归属当作自然到期。
	for _, args := range [][3]string{{"other", "edu", "a"}, {"demo", "other", "a"}, {"demo", "edu", "b"}} {
		_, err = v.Verify(raw, args[0], args[1], args[2], 101)
		require.ErrorIs(t, err, tenanttoken.ErrInvalid)
	}
	_, err = v.Verify(raw, "demo", "edu", "a", 99)
	require.ErrorIs(t, err, tenanttoken.ErrInvalid)
	_, other := keyPair(t)
	_, err = other.Verify(raw, "demo", "edu", "a", 101)
	require.ErrorIs(t, err, tenanttoken.ErrInvalid)
	_, err = v.Verify(raw+"x", "demo", "edu", "a", 101)
	require.ErrorIs(t, err, tenanttoken.ErrInvalid)
	again, err := v.Verify(raw, "demo", "edu", "a", 199)
	require.NoError(t, err)
	require.Equal(t, c, again)
	_, err = v.Verify(raw, "demo", "edu", "a", 200)
	require.ErrorIs(t, err, tenanttoken.ErrExpired)
}

func TestLongTokenVerification(t *testing.T) {
	s, v := keyPair(t)
	project := strings.Repeat("p", 800)
	token, err := s.Sign(project, "default", "unit", 100, 200, 1, 0)
	require.NoError(t, err)
	require.Less(t, len(token), 512)
	_, err = v.Verify(token, project, "default", "unit", 100)
	require.NoError(t, err)
	// 项目长度不再影响票面尺寸，超长请求依然拒绝。
	_, err = v.Verify(token+strings.Repeat("x", 3072), project, "default", "unit", 101)
	require.ErrorIs(t, err, tenanttoken.ErrInvalid)
}

func TestConcurrentVerification(t *testing.T) {
	s, v := keyPair(t)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for revision := range uint64(8) {
		raw, err := s.Sign("demo", "edu", "unit", 100, 200, revision, 0)
		require.NoError(t, err)
		// 并发验签也必须返回各自凭证的修订。
		for range 8 {
			wg.Go(func() {
				<-start
				for range 10 {
					c, err := v.Verify(raw, "demo", "edu", "unit", 101)
					if err != nil || c.Revision != revision {
						t.Error("同一单位的不同凭证串用修订")
						return
					}
				}
			})
		}
	}
	close(start)
	wg.Wait()
}

// 不同单位轮流访问同一监听器。签发在计时前完成。
func BenchmarkValidityWorkingSet(b *testing.B) {
	for _, size := range []int{512, 8192} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			s, v := keyPair(b)
			now := time.Now().Unix()
			raw, ids := make([]string, size), make([]string, size)
			for i := range raw {
				ids[i] = strconv.Itoa(i)
				token, err := s.Sign("demo", "default", ids[i], now, 0, 1, 0)
				require.NoError(b, err)
				raw[i] = token
			}
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				if _, err := v.Verify(raw[i], "demo", "default", ids[i], now); err != nil {
					b.Fatal(err)
				}
				i = (i + 1) % size
			}
		})
	}
}

// 覆盖真实中间件链、元数据及 Header 解析。包含 httptest 的请求构造与响应记录成本。
func BenchmarkHTTPValidity(b *testing.B) {
	s, v := keyPair(b)
	token, err := s.Sign("demo", "default", "unit", time.Now().Unix(), 0, 1, 0)
	require.NoError(b, err)
	srv := handler(&gate{project: "demo", keys: v}, "header")
	b.ReportAllocs()
	for b.Loop() {
		if w := request(srv, "unit", token, nil); w.Code != 200 || w.Header().Get("Checked") != "true" {
			b.Fatal("请求未通过中间件")
		}
	}
}
