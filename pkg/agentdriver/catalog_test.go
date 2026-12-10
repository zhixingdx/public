package agentdriver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 验证腾讯 SDK 实际发出的签名、翻页与可绑定项，执行 AppKey 不参与目录请求。
func TestTencentCatalog(t *testing.T) {
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "lke.tencentcloudapi.com" || r.Header.Get("X-TC-Action") != "ListApp" || !strings.HasPrefix(r.Header.Get("Authorization"), "TC3-HMAC-SHA256 ") {
			t.Fatalf("unexpected directory request for %s", r.URL.Host)
		}
		var params struct{ PageNumber, PageSize int }
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil || params.PageNumber != 2 || params.PageSize != 10 {
			t.Fatal("incorrect pagination", params, err)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"Response":{"Total":"22","List":[{"AppBizId":"A","Name":"one"},{"AppBizId":"B","Name":"two"}],"RequestId":"test"}}`))}, nil
	})
	driver := NewHTTPDriver(&http.Client{Transport: transport})
	page, err := driver.Discover(context.Background(), CatalogQuery{Provider: "tencent_adp", DiscoveryKey: `{"secretID":"fake","secretKey":"fixture","region":"ap-guangzhou"}`, Application: "B", Page: 2, Size: 10})
	if err != nil || !page.More || len(page.Applications) != 2 || page.Applications[0].Bindable || !page.Applications[1].Bindable {
		t.Fatalf("unexpected page: %+v, %v", page, err)
	}
}
