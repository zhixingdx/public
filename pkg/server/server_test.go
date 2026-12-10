package server_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport/http"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/lang"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/server"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestValidateConfigRejectsUnsafeOptionsWithoutPanic(t *testing.T) {
	base := &config.Config{
		Server: &config.Server{
			Scope:      "platform",
			HttpManage: &config.ServerItem{Addr: "127.0.0.1:0"},
		},
		ManageAuth: &config.Auth{Type: "iam", Addr: "127.0.0.1:9000", TenantID: "0"},
	}
	require.NoError(t, server.ValidateConfig(base))

	badScope := &config.Config{Server: &config.Server{Scope: "unknown"}}
	require.ErrorContains(t, server.ValidateConfig(badScope), "server.scope")

	badHTTPMTLS := &config.Config{
		Server: &config.Server{
			Scope:      "platform",
			HttpPortal: &config.ServerItem{Addr: "127.0.0.1:0", Mtls: &config.MutualTLS{}},
		},
	}
	require.ErrorContains(t, server.ValidateConfig(badHTTPMTLS), "mtls 仅用于内网 server.grpc")

	_, err := server.NewHTTPServer(&config.ServerItem{Addr: "127.0.0.1:0", Mtls: &config.MutualTLS{}}, nil, nil, nil)
	require.ErrorContains(t, err, "mtls 仅用于内网 server.grpc")

	_, err = server.NewGRPCServer(&config.ServerItem{
		Addr: "127.0.0.1:0",
		Mtls: &config.MutualTLS{CertFile: "/missing/c", KeyFile: "/missing/k", ClientCAFile: "/missing/ca"},
	}, nil, nil)
	require.ErrorContains(t, err, "server.grpc.mtls")
}

type echoPayload struct {
	Name string `json:"name"`
}

func TestNewHTTPServerBodyLimitsFourLanguagesAndPreservesHijacker(t *testing.T) {
	commonLang := lang.NewCommonLang(nil, log.DefaultLogger)
	srv, err := server.NewHTTPServer(
		&config.ServerItem{Addr: "127.0.0.1:0"},
		nil,
		log.DefaultLogger,
		commonLang,
		server.WithMaxBodyBytes(64),
	)
	require.NoError(t, err)
	require.NotNil(t, srv)

	r := srv.Route("/")
	r.POST("/echo", func(ctx http.Context) error {
		var in echoPayload
		if err := ctx.Bind(&in); err != nil {
			return err
		}
		return ctx.Result(stdhttp.StatusOK, in)
	})
	srv.Handle("/ws", stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, req *stdhttp.Request) {
		_, ok := w.(stdhttp.Hijacker)
		if !ok {
			w.WriteHeader(stdhttp.StatusInternalServerError)
			return
		}
		w.WriteHeader(stdhttp.StatusSwitchingProtocols)
	}))

	// 1. Content-Length 超限在进入解码器前直接返回四语种 413。
	oversized := strings.Repeat("a", 128)
	req := httptest.NewRequest(stdhttp.MethodPost, "/echo", strings.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", "zh-CN")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	require.Equal(t, stdhttp.StatusRequestEntityTooLarge, rec.Code)
	require.Contains(t, rec.Body.String(), "PAYLOAD_TOO_LARGE")
	require.Contains(t, rec.Body.String(), "请求体超过允许的大小上限")

	// 2. Chunked 未知长度流式超限在 RequestDecoder 中映射为俄语 413（而非 400 CODEC）。
	chunkedReq := httptest.NewRequest(stdhttp.MethodPost, "/echo", io.NopCloser(bytes.NewReader([]byte(`{"name":"`+oversized+`"}`))))
	chunkedReq.ContentLength = -1
	chunkedReq.Header.Set("Content-Type", "application/json")
	chunkedReq.Header.Set("Accept-Language", "ru")
	chunkedRec := httptest.NewRecorder()
	srv.ServeHTTP(chunkedRec, chunkedReq)
	require.Equal(t, stdhttp.StatusRequestEntityTooLarge, chunkedRec.Code)
	require.Contains(t, chunkedRec.Body.String(), "Размер тела запроса")

	// 3. WebSocket Upgrade 请求不丢失底层 ResponseWriter 接口。
	ts := httptest.NewServer(srv)
	defer ts.Close()
	wsReq, err := stdhttp.NewRequest(stdhttp.MethodGet, ts.URL+"/ws", nil)
	require.NoError(t, err)
	wsReq.Header.Set("Connection", "Upgrade")
	wsReq.Header.Set("Upgrade", "websocket")
	resp, err := ts.Client().Do(wsReq)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, stdhttp.StatusSwitchingProtocols, resp.StatusCode)
}

func TestLocalizedGRPCErrorMiddlewareRedactsRawErrors(t *testing.T) {
	commonLang := lang.NewCommonLang(nil, log.DefaultLogger)
	mw := server.LocalizedGRPCErrorMiddleware(commonLang)

	// 1. 原始 SQL / 驱动错误被脱敏为标准 500，不泄露内部表名。
	_, err := mw(func(context.Context, any) (any, error) {
		return nil, errors.New("Error 1146: Table 'secret_db.users' doesn't exist")
	})(context.Background(), nil)
	se := kerrors.FromError(err)
	require.Equal(t, int32(500), se.Code)
	require.NotContains(t, se.Message, "secret_db")

	// 2. 已分类业务错误保持原样。
	bizErr := kerrors.BadRequest("CUSTOM_REASON", "safe message")
	_, err = mw(func(context.Context, any) (any, error) {
		return nil, bizErr
	})(context.Background(), nil)
	require.Equal(t, bizErr, err)

	// 3. 下游原始 gRPC status 错误保留状态码但剥离调试文本。
	_, err = mw(func(context.Context, any) (any, error) {
		return nil, status.Error(codes.Unavailable, "dial tcp 10.0.1.9:9000: connection refused")
	})(context.Background(), nil)
	st, ok := status.FromError(err)
	require.True(t, ok)
	require.Equal(t, codes.Unavailable, st.Code())
	require.NotContains(t, st.Message(), "10.0.1.9")
}
