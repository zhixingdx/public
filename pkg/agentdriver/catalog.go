// Package agentdriver 实现供应商的发现与直连执行。
package agentdriver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	tc "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common"
	tchttp "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/http"
	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common/profile"
)

// CatalogQuery 由已鉴权的连接所有者使用，密钥和地址均来自保存的连接。
type CatalogQuery struct {
	AdditionalApplications                               []string
	Provider, Endpoint, DiscoveryKey, Application, Title string
	Page, Size                                           int
}
type Application struct {
	ID, Name string
	Bindable bool
}
type CatalogPage struct {
	Source       string
	Applications []Application
	More         bool
}

func (r *httpDriver) Discover(ctx context.Context, q CatalogQuery) (CatalogPage, error) {
	if q.Page < 1 || q.Size < 10 || q.Size > 100 || q.Page > 100 {
		return CatalogPage{}, ErrConfiguration
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	adapter, ok := adapters[q.Provider]
	if !ok {
		return CatalogPage{}, ErrConfiguration
	}
	if q.DiscoveryKey != "" {
		if adapter.discover == nil {
			return CatalogPage{}, ErrConfiguration
		}
		return adapter.discover(r, ctx, q)
	}
	page := CatalogPage{Source: "configured"}
	apps := []Application{{q.Application, q.Title, true}}
	for _, name := range q.AdditionalApplications {
		apps = append(apps, Application{name, name, true})
	}
	start := (q.Page - 1) * q.Size
	if start < len(apps) {
		end := min(start+q.Size, len(apps))
		page.Applications = apps[start:end]
		page.More = end < len(apps)
	}
	return page, nil
}

func (r *httpDriver) huaweiCatalog(ctx context.Context, q CatalogQuery) (CatalogPage, error) {
	var key struct{ Endpoint, Token string }
	if json.Unmarshal([]byte(q.DiscoveryKey), &key) != nil || key.Token == "" || strings.TrimSpace(key.Token) != key.Token || strings.ContainsAny(key.Token, "\r\n\x00") {
		return CatalogPage{}, ErrConfiguration
	}
	u, err := url.Parse(key.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return CatalogPage{}, ErrConfiguration
	}
	offset := 1 + (q.Page-1)*q.Size
	if offset > 1000 {
		return CatalogPage{}, ErrConfiguration
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/core/runtimes"
	u.RawQuery = url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(q.Size)}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return CatalogPage{}, ErrConfiguration
	}
	req.Header.Set("X-Auth-Token", key.Token)
	resp, err := r.client.Do(req)
	if err != nil {
		return CatalogPage{}, ErrUpstream
	}
	defer func() { _ = resp.Body.Close() }()
	var reply struct {
		Total int
		Items []struct{ ID, Name string }
	}
	if resp.StatusCode != 200 {
		return CatalogPage{}, ErrUpstream
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, externalAgentBodyLimit+1))
	if err != nil || len(body) > externalAgentBodyLimit || json.Unmarshal(body, &reply) != nil || reply.Items == nil {
		return CatalogPage{}, ErrUpstream
	}
	page := CatalogPage{Source: "remote", More: offset+len(reply.Items) <= reply.Total && len(reply.Items) > 0 && offset+q.Size <= 1000}
	for _, item := range reply.Items {
		if item.ID == "" || !externalAgentArtsIdentifier(item.Name) {
			return CatalogPage{}, ErrUpstream
		}
		page.Applications = append(page.Applications, Application{item.Name, item.Name, item.Name == q.Application || slices.Contains(q.AdditionalApplications, item.Name)})
	}
	return page, nil
}

// 腾讯 SDK 负责 TC3 签名。仅允许固定目录域名，限制响应大小并拒绝重定向。
type tencentTransport struct{ client *http.Client }

func (t tencentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "lke.tencentcloudapi.com" {
		return nil, ErrConfiguration
	}
	response, err := t.client.Do(req)
	if err != nil {
		return nil, ErrUpstream
	}
	if response.StatusCode/100 != 2 {
		_ = response.Body.Close()
		return nil, ErrUpstream
	}
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(response.Body, externalAgentBodyLimit), response.Body}
	return response, nil
}
func (r *httpDriver) tencentCatalog(ctx context.Context, q CatalogQuery) (CatalogPage, error) {
	var key struct{ SecretID, SecretKey, Region, Token string }
	if json.Unmarshal([]byte(q.DiscoveryKey), &key) != nil || key.SecretID == "" || key.SecretKey == "" || key.Region == "" {
		return CatalogPage{}, ErrConfiguration
	}
	cfg := profile.NewClientProfile()
	cfg.HttpProfile.Endpoint = "lke.tencentcloudapi.com"
	client := tc.NewCommonClient(tc.NewTokenCredential(key.SecretID, key.SecretKey, key.Token), key.Region, cfg)
	client.WithHttpTransport(tencentTransport{r.client})
	req := tchttp.NewCommonRequest("lke", "2023-11-30", "ListApp")
	req.SetContext(ctx)
	if err := req.SetActionParameters(map[string]any{"PageNumber": q.Page, "PageSize": q.Size}); err != nil {
		return CatalogPage{}, ErrConfiguration
	}
	resp := tchttp.NewCommonResponse()
	if err := client.Send(req, resp); err != nil {
		return CatalogPage{}, ErrUpstream
	}
	var reply struct {
		Response struct {
			Total string
			List  []struct{ AppBizID, Name string }
		}
	}
	if json.Unmarshal(resp.GetBody(), &reply) != nil || reply.Response.List == nil {
		return CatalogPage{}, ErrUpstream
	}
	total, err := strconv.Atoi(reply.Response.Total)
	if err != nil {
		return CatalogPage{}, ErrUpstream
	}
	page := CatalogPage{Source: "remote", More: q.Page*q.Size < total}
	for _, item := range reply.Response.List {
		if item.AppBizID == "" {
			return CatalogPage{}, fmt.Errorf("%w: missing application ID", ErrUpstream)
		}
		page.Applications = append(page.Applications, Application{item.AppBizID, item.Name, item.AppBizID == q.Application})
	}
	return page, nil
}
