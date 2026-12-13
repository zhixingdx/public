package lang

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-kratos/kratos/v3/transport"
	"github.com/stretchr/testify/require"
)

type stubHeader http.Header

func (h stubHeader) Get(key string) string      { return http.Header(h).Get(key) }
func (h stubHeader) Set(key, value string)      { http.Header(h).Set(key, value) }
func (h stubHeader) Add(key, value string)      { http.Header(h).Add(key, value) }
func (h stubHeader) Keys() []string             { return nil }
func (h stubHeader) Values(key string) []string { return http.Header(h).Values(key) }

type stubTransport struct {
	header stubHeader
}

func (t *stubTransport) Kind() transport.Kind            { return transport.KindHTTP }
func (t *stubTransport) Endpoint() string                { return "" }
func (t *stubTransport) Operation() string               { return "/op" }
func (t *stubTransport) RequestHeader() transport.Header { return t.header }
func (t *stubTransport) ReplyHeader() transport.Header   { return stubHeader(http.Header{}) }

func ctxWithAcceptLanguage(accept string) context.Context {
	h := http.Header{}
	h.Set("Accept-Language", accept)
	return transport.NewServerContext(context.Background(), &stubTransport{header: stubHeader(h)})
}

func TestGetAcceptArrTrimsWhitespaceAndCreateLocalContentMapRejectsInjection(t *testing.T) {
	ctx := ctxWithAcceptLanguage(`en-US;q=0.8, zh-Hant-HK;q=0.9, zh"')) OR 1=1--;q=1.0, *;q=0.5`)
	got := CreateLocalContentMap(ctx, "运动会")
	require.Equal(t, map[string]string{
		"zh-Hant-HK": "运动会",
		"zh":         "运动会",
		"en-US":      "运动会",
		"en":         "运动会",
	}, got)
}
