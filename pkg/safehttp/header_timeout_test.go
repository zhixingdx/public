package safehttp

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// 非流式推理可能完成后才返回首个响应头。用虚拟时间验证长请求不被默认值截断，短截止仍优先。
func TestResponseHeaderBudget(t *testing.T) {
	for _, tc := range []struct {
		name              string
		slow              bool
		deadline, elapsed time.Duration
		ok                bool
	}{
		{"default", false, 90 * time.Second, 15 * time.Second, false},
		{"delayedResponse", true, 90 * time.Second, 21 * time.Second, true},
		{"earlierDeadline", true, 5 * time.Second, 5 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var client *http.Client
				var e error
				if tc.slow {
					client, e = NewPublicClientWithHeaderTimeout(2*time.Minute, 2*time.Minute, nil)
				} else {
					client, e = NewPublicClientWithPrivateTargets(2*time.Minute, nil)
				}
				require.NoError(t, e)
				defer client.CloseIdleConnections()
				done := make(chan struct{})
				defer close(done)
				tr := client.Transport.(*validatingTransport)
				// 仅替换实际拨号，保留请求校验和完整 HTTP 往返。
				tr.base.DialContext = func(context.Context, string, string) (net.Conn, error) {
					c, s := net.Pipe()
					go func() {
						defer s.Close()
						req, err := http.ReadRequest(bufio.NewReader(s))
						if err != nil {
							return
						}
						req.Body.Close()
						select {
						case <-done:
							return
						case <-time.After(21 * time.Second):
						}
						_, _ = io.WriteString(s, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
					}()
					return c, nil
				}
				ctx, cancel := context.WithTimeout(t.Context(), tc.deadline)
				defer cancel()
				req, e := http.NewRequestWithContext(ctx, "GET", "http://93.184.216.34/slow", nil)
				require.NoError(t, e)
				start := time.Now()
				resp, e := client.Do(req)
				if resp != nil {
					resp.Body.Close()
				}
				if tc.ok {
					require.NoError(t, e)
					require.Equal(t, 200, resp.StatusCode)
				} else {
					require.Error(t, e)
				}
				require.Equal(t, tc.elapsed, time.Since(start))
			})
		})
	}
}

// TestHeaderTimeoutLimits 验证长响应仍需有限时长，且拒绝无效的私网授权和特殊用途地址。
func TestHeaderTimeoutLimits(t *testing.T) {
	for _, d := range []time.Duration{-time.Second, 0, 121 * time.Second} {
		_, e := NewPublicClientWithHeaderTimeout(2*time.Minute, d, nil)
		require.Error(t, e)
	}
	_, err := NewPublicClientWithHeaderTimeout(time.Minute, time.Minute, map[string][]string{"*.example.org": {"10.0.0.0/8"}})
	require.Error(t, err)
	client, err := NewPublicClientWithHeaderTimeout(time.Minute, time.Minute, nil)
	require.NoError(t, err)
	defer client.CloseIdleConnections()
	for _, host := range []string{"198.18.0.1", "127.0.0.1", "169.254.169.254"} {
		_, e := client.Get("https://" + host + "/")
		require.ErrorContains(t, e, "不允许")
	}
}
