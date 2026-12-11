package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestExplicitDisabledRoute(t *testing.T) {
	dir := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("rules.json", `{"rules":[{"id":"legacy","enabled":false}]}`)
	write("key", "test")
	exists := true
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if !exists {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case "GET":
			w.Write([]byte(`{"value":{"id":"dev.legacy"}}`))
		case "DELETE":
			exists = false
		default:
			t.Errorf("异常请求: %s", r.Method)
		}
	}))
	defer server.Close()
	for i := 0; i < 2; i++ {
		if err := syncRules(context.Background(), []string{"--dir", dir, "--namespace", "dev", "--admin-url", server.URL, "--key-file", filepath.Join(dir, "key")}); err != nil {
			t.Fatal(err)
		}
	}
	path := " /apisix/admin/routes/dev.legacy"
	if !reflect.DeepEqual(calls, []string{"GET" + path, "DELETE" + path, "GET" + path}) {
		t.Fatal(calls)
	}
}

func TestTemplateList(t *testing.T) {
	dir := t.TempDir()
	load := func(raw string) ([]change, error) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, "rules.json"), []byte(raw), 0600); e != nil {
			t.Fatal(e)
		}
		return loadPlan(dir, "dev", nil)
	}
	plan, err := load(`{"settings":{"sites":["a.example.com"]},"rules":[{"id":"global-cors","enabled":true,"template":"cors","parameters":{"allow_origins_by_regex":["^https://a$"],"max_age":123}},{"id":"opts-a","enabled":true,"template":"options-204","parameters":{"hosts":{"$ref":"sites"}}},{"id":"opts-b","enabled":true,"template":"options-204","parameters":{"hosts":["b.example.com"]}},{"id":"native","enabled":true,"resource":"routes","value":{"uri":"/check"}}]}`)
	if err != nil {
		t.Fatal(err)
	}
	linkPreflight(plan)
	meta := field(plan[0].value, "plugins", "cors", "_meta")
	if !reflect.DeepEqual(meta["filter"], []any{[]any{"route_id", "~=", "dev.opts-a"}, []any{"route_id", "~=", "dev.opts-b"}}) {
		t.Fatal(meta)
	}
	for _, c := range plan[1:3] {
		if field(c.value, "plugins", "cors")["max_age"] != float64(123) {
			t.Fatal(c)
		}
	}
	for _, raw := range []string{
		`{"rules":[{"id":"dup","template":"cors","enabled":false},{"id":"dup","enabled":false}]}`,
		`{"rules":[{"id":"bad","template":"cors","enabled":true,"parameters":{"allow_origins_by_regex":[]}}]}`,
		`{"rules":[{"id":"bad","template":"security","enabled":true,"parameters":{"typo":1}}]}`,
		`{"rules":[{"id":"bad","template":"missing","enabled":false}]}`,
		`{"rules":[{"id":"bad","template":"security","enable":true}]}`,
	} {
		if _, err = load(raw); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestGatewayTemplateDefaults(t *testing.T) {
	dir := t.TempDir()
	const cfg = `{"rules":[
 {"id":"admin","template":"gateway-admin","enabled":true},
 {"id":"safe","template":"security","enabled":true},
 {"id":"cors","template":"cors","enabled":true},
 {"id":"preflight","template":"options-204","enabled":true},
 {"id":"https","template":"force-https","enabled":true},
 {"id":"www","template":"canonical-www","enabled":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "rules.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := loadPlan(dir, "gateway", object{"adminUpstream": object{"type": "roundrobin", "nodes": object{"127.0.0.1:9180": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	cors := field(plan[2].value, "plugins", "cors")
	if cors["allow_methods"] != "*" || cors["allow_headers"] != "*" || cors["max_age"] != float64(5) || !reflect.DeepEqual(cors["allow_origins_by_regex"], []any{`^https://portal\.example\.com$`}) {
		t.Fatal(cors)
	}
	if !reflect.DeepEqual(plan[0].value["hosts"], []any{"gateway.example.com"}) || field(plan[4].value, "plugins", "redirect")["http_to_https"] != true || field(plan[5].value, "plugins", "redirect")["uri"] != "https://www.$host$request_uri" {
		t.Fatal(plan)
	}
}

func TestAdminServiceDNS(t *testing.T) {
	const service = "custom-admin.tenant-test.svc.private.example"
	rt, err := adminRuntime(service, "9280")
	if err != nil {
		t.Fatal(err)
	}
	nodes := items(field(rt, "adminUpstream"), "nodes")
	if !reflect.DeepEqual(nodes, []object{{"host": service, "port": 9280, "weight": 1}}) {
		t.Fatal(nodes)
	}
	if _, err = adminRuntime(service, "$(CUSTOM_ADMIN_SERVICE_PORT)"); err == nil {
		t.Fatal("端口未注入应当报错")
	}
}

func TestWebS3ReleasePrefix(t *testing.T) {
	enabled := true
	params := object{"hosts": []any{"tenant.example.com"}, "originHost": "bucket.example.com", "prefix": object{"$ref": "release"}}
	spec := ruleFile{ID: "web-tenant", Template: "web-s3", Enabled: &enabled, Parameters: params}
	result, err := spec.expand("dev-web", object{"release": "/web/tenant/dev/"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := field(result.value, "upstream")
	if result.id != "dev-web.web-tenant" || upstream["upstream_host"] != "bucket.example.com" || field(upstream, "tls")["verify"] != true {
		t.Fatal(result)
	}
	rewrite := field(result.value, "plugins", "proxy-rewrite")["regex_uri"].([]any)
	if rewrite[1] != "/web/tenant/dev/$1" || rewrite[3] != "/web/tenant/dev/index.html" {
		t.Fatal(rewrite)
	}
	for _, bad := range []string{"", "../site", "web/../private", "web//site", "web/$1", "http://example.com"} {
		if _, err := spec.expand("dev-web", object{"release": bad}, nil); err == nil {
			t.Errorf("接受无效对象前缀 %q", bad)
		}
	}
}
