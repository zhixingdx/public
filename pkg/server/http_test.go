package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/stretchr/testify/require"
	"github.com/zhixingdx/public/pkg/lang"
)

type headerCarrier http.Header

func (h headerCarrier) Get(key string) string      { return http.Header(h).Get(key) }
func (h headerCarrier) Set(key, val string)        { http.Header(h).Set(key, val) }
func (h headerCarrier) Add(key, val string)        { http.Header(h).Add(key, val) }
func (h headerCarrier) Values(key string) []string { return http.Header(h).Values(key) }
func (h headerCarrier) Keys() []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	return keys
}

type mockHTTPTransporter struct {
	reqHeader headerCarrier
	rspHeader headerCarrier
}

func (m *mockHTTPTransporter) Kind() transport.Kind            { return transport.KindHTTP }
func (m *mockHTTPTransporter) Endpoint() string                { return "http://127.0.0.1" }
func (m *mockHTTPTransporter) Operation() string               { return "/test/Op" }
func (m *mockHTTPTransporter) RequestHeader() transport.Header { return m.reqHeader }
func (m *mockHTTPTransporter) ReplyHeader() transport.Header   { return m.rspHeader }

func TestLocalizedHTTPErrorEncoderLocalizesCodecAndMasksRawErrors(t *testing.T) {
	commonLang := lang.NewCommonLang(nil, nil)
	encoder := LocalizedHTTPErrorEncoder(commonLang)

	cases := []struct {
		name       string
		headerKey  string
		headerVal  string
		inputErr   error
		wantStatus int
		wantNotSub string
		wantNonEmp string
	}{
		{
			name:       "codec_zh_via_accept_language",
			headerKey:  "Accept-Language",
			headerVal:  "zh-CN",
			inputErr:   kerrors.BadRequest("CODEC", "proto: syntax error (line 1:2): invalid value"),
			wantStatus: http.StatusBadRequest,
			wantNotSub: "proto:",
			wantNonEmp: "参数",
		},
		{
			name:       "codec_ru_via_x_md_global_language_before_metadata_mw",
			headerKey:  "x-md-global-language",
			headerVal:  "ru",
			inputErr:   kerrors.BadRequest("CODEC", "invalid character '}' looking for beginning of value"),
			wantStatus: http.StatusBadRequest,
			wantNotSub: "invalid character",
			wantNonEmp: "параметр",
		},
		{
			name:       "unclassified_raw_db_error_masked",
			headerKey:  "Accept-Language",
			headerVal:  "en",
			inputErr:   errors.New("Error 1054: Unknown column 'secret_col' in 'where clause'"),
			wantStatus: http.StatusInternalServerError,
			wantNotSub: "secret_col",
			wantNonEmp: "Request",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/test", bytes.NewBufferString("{}"))
			req.Header.Set(tc.headerKey, tc.headerVal)
			ctx := transport.NewServerContext(req.Context(), &mockHTTPTransporter{
				reqHeader: headerCarrier(req.Header),
				rspHeader: headerCarrier(http.Header{}),
			})
			req = req.WithContext(ctx)
			rec := httptest.NewRecorder()

			encoder(rec, req, tc.inputErr)
			require.Equal(t, tc.wantStatus, rec.Code)

			var body kerrors.Status
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.NotContains(t, body.Message, tc.wantNotSub)
			require.Contains(t, body.Message, tc.wantNonEmp)
		})
	}
}
