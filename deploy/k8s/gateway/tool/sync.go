package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)

const manager = "gateway-sync"

type ruleFile struct {
	ID         string `json:"id"`
	Template   string `json:"template"`
	Parameters object `json:"parameters"`
	Enabled    *bool  `json:"enabled"`
	Resource   string `json:"resource"`
	Value      object `json:"value"`
}
type change struct {
	name, kind, id string
	value          object
	exists         bool
}
type adminClient struct {
	base, key string
	http      *http.Client
}

func (a adminClient) request(ctx context.Context, method, path string, v any) (object, int, error) {
	var buf bytes.Buffer
	if v != nil {
		if err := json.NewEncoder(&buf).Encode(v); err != nil {
			return nil, 0, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+"/"+path, &buf)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-API-KEY", a.key)
	req.Header.Set("Content-Type", "application/json")
	r, err := a.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer r.Body.Close()
	if (method == "GET" || method == "DELETE") && r.StatusCode == 404 {
		return nil, 404, nil
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return nil, r.StatusCode, err
	}
	if r.StatusCode/100 != 2 {
		return nil, r.StatusCode, fmt.Errorf("%s %s: HTTP %d: %.900s", method, path, r.StatusCode, b)
	}
	if method != "GET" {
		return nil, r.StatusCode, nil
	}
	var o object
	err = json.Unmarshal(b, &o)
	return o, r.StatusCode, err
}
func resolve(v any, settings object) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 1 {
			if key, ok := x["$ref"].(string); ok {
				var val any = settings
				for _, p := range strings.Split(key, ".") {
					m, _ := val.(map[string]any)
					var found bool
					val, found = m[p]
					if !found {
						return nil, fmt.Errorf("找不到变量 %s", key)
					}
				}
				// 各条规则可引用同一对象，并分别覆盖其中的字段。
				if _, ok := val.(map[string]any); ok {
					raw, err := json.Marshal(val)
					if err != nil {
						return nil, err
					}
					err = json.Unmarshal(raw, &val)
					return val, err
				}
				return val, nil
			}
			if key, ok := x["$env"].(string); ok {
				val, found := os.LookupEnv(key)
				if !found || val == "" {
					return nil, fmt.Errorf("环境变量 %s 未设置", key)
				}
				return val, nil
			}
		}
		out := object{}
		for k, sub := range x {
			w, e := resolve(sub, settings)
			if e != nil {
				return nil, e
			}
			out[k] = w
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, sub := range x {
			w, e := resolve(sub, settings)
			if e != nil {
				return nil, e
			}
			out[i] = w
		}
		return out, nil
	}
	return v, nil
}
func resourceID(ns, slug string) string {
	id := ns + "." + slug
	if len(id) <= 64 {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return ns[:min(len(ns), 64-18-len(slug))] + "-" + fmt.Sprintf("%x", sum[:8]) + "." + slug
}
func loadPlan(dir, ns string, runtime object) ([]change, error) {
	if !dnsLabel.MatchString(ns) || len(ns) > 63 {
		return nil, errors.New("需要有效的 Kubernetes 命名空间")
	}
	var config struct {
		Settings object     `json:"settings"`
		Rules    []ruleFile `json:"rules"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "rules.json"))
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return nil, fmt.Errorf("rules.json: %w", err)
	}
	if !json.Valid(data) || config.Rules == nil {
		return nil, errors.New("rules.json 需要一个 rules 列表和完整的 JSON")
	}
	if config.Settings == nil {
		config.Settings = object{}
	}
	var plan []change
	ids := map[string]bool{}
	for _, spec := range config.Rules {
		name := spec.ID
		if !dnsLabel.MatchString(name) || len(name) > 32 || ids[name] {
			return nil, fmt.Errorf("规则 id 无效或重复: %q", name)
		}
		ids[name] = true
		if spec.Enabled == nil {
			return nil, fmt.Errorf("%s 需要明确填写 enabled", name)
		}
		c, err := spec.expand(ns, config.Settings, runtime)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		id := c.id
		if *spec.Enabled {
			c.value["id"] = id
			if c.kind == "routes" {
				hosts, ok := c.value["hosts"].([]any)
				if _, specified := c.value["hosts"]; specified && (!ok || len(hosts) == 0) {
					return nil, fmt.Errorf("%s 需要配置 hosts", name)
				}
				for _, h := range hosts {
					v, ok := h.(string)
					if !ok || strings.TrimSpace(v) == "" {
						return nil, fmt.Errorf("%s 的 hosts 无效", name)
					}
				}
				labels := field(c.value, "labels")
				if labels == nil {
					labels = object{}
					c.value["labels"] = labels
				}
				labels["managed-by"] = manager
				labels["k8s-namespace"] = ns
				if _, ok := c.value["name"]; !ok {
					c.value["name"] = id
				}
			}
			if cors := field(c.value, "plugins", "cors"); cors != nil {
				if origins, ok := cors["allow_origins_by_regex"].([]any); ok && len(origins) == 0 {
					return nil, fmt.Errorf("%s 的 CORS 正则列表为空", name)
				}
			}
		}
		plan = append(plan, c)
	}

	return plan, nil
}
func linkPreflight(plan []change) {
	var cors object
	for _, c := range plan {
		if c.name == "cors" && c.value != nil {
			cors = field(c.value, "plugins", "cors")
		}
	}
	if cors == nil {
		return
	}
	// 全局 cors 在 rewrite 阶段结束预检；让所有启用的 204 模板分别处理各自的预检。
	var exclude []any
	for _, c := range plan {
		if c.name != "options-204" || c.value == nil {
			continue
		}
		plugins := field(c.value, "plugins")
		if plugins == nil {
			plugins = object{}
			c.value["plugins"] = plugins
		}
		clone, _ := json.Marshal(cors)
		var local object
		_ = json.Unmarshal(clone, &local)
		plugins["cors"] = local
		exclude = append(exclude, []any{"route_id", "~=", c.id})
	}
	if len(exclude) == 0 {
		return
	}
	meta := field(cors, "_meta")
	if meta == nil {
		meta = object{}
		cors["_meta"] = meta
	}
	if prior, ok := meta["filter"].([]any); ok && len(prior) > 0 {
		exclude = append([]any{prior}, exclude...)
	}
	meta["filter"] = exclude
}

// render 和 sync 共用集群注入的管理 Service 地址，确保预览与实际写入一致。
func adminRuntime(host, port string) (object, error) {
	if host == "" && port == "" {
		return object{}, nil
	}
	n, err := strconv.Atoi(port)
	if host == "" || err != nil || n < 1 || n > 65535 {
		return nil, errors.New("ADMIN_HOST 和 ADMIN_PORT 需要指定 Service 地址和有效端口")
	}
	if net.ParseIP(host) == nil {
		for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
			if len(label) > 63 || !dnsLabel.MatchString(label) {
				return nil, fmt.Errorf("无效的 ADMIN_HOST %q", host)
			}
		}
	}
	return object{"adminUpstream": object{"type": "roundrobin", "nodes": []any{object{"host": host, "port": n, "weight": 1}}}}, nil
}

func syncRules(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	dir := fs.String("dir", textEnv("RULES_DIR", "/rules"), "JSON 目录")
	ns := fs.String("namespace", os.Getenv("GATEWAY_NAMESPACE"), "固定 ID 前缀")
	endpoint := fs.String("admin-url", os.Getenv("GATEWAY_ADMIN_URL"), "Admin API 服务根地址")
	keyFile := fs.String("key-file", textEnv("GATEWAY_ADMIN_KEY_FILE", "/credentials/admin"), "Admin Key 文件")
	if e := fs.Parse(args); e != nil {
		return e
	}
	host, port := os.Getenv("ADMIN_HOST"), os.Getenv("ADMIN_PORT")
	if *endpoint == "" && host != "" {
		*endpoint = "http://" + net.JoinHostPort(host, port)
	}
	u, e := url.Parse(*endpoint)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return errors.New("需要有效的 Admin Service 地址")
	}
	runtime, e := adminRuntime(host, port)
	if e != nil {
		return e
	}
	plan, e := loadPlan(*dir, *ns, runtime)
	if e != nil {
		return e
	}
	linkPreflight(plan)
	key, e := os.ReadFile(*keyFile)
	if e != nil {
		return e
	}
	a := adminClient{strings.TrimRight(*endpoint, "/") + "/apisix/admin", strings.TrimSpace(string(key)), &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	validation := map[string][]object{}
	var ledger *ownership
	for i := range plan {
		c := &plan[i]
		current, status, e := a.request(ctx, "GET", c.kind+"/"+c.id, nil)
		if e != nil {
			return e
		}
		c.exists = status == 200
		if c.kind == "global_rules" && ledger == nil {
			ledger, e = openOwnership(ctx, *ns)
			if e != nil {
				return e
			}
		}
		if c.exists && c.value != nil {
			owned := false
			if c.kind == "routes" {
				labels := field(current, "value", "labels")
				owned = str(labels, "managed-by") == manager && str(labels, "k8s-namespace") == *ns
			} else {
				owned = ledger.owns(c.id)
			}
			if !owned {
				return fmt.Errorf("%s/%s 已被其他管理方占用", c.kind, c.id)
			}
		}
		if c.value != nil {
			validation[c.kind] = append(validation[c.kind], c.value)
		}
	}
	if len(validation) > 0 {
		if _, _, e = a.request(ctx, "POST", "configs/validate", validation); e != nil {
			return e
		}
	}
	for _, c := range plan {
		path := c.kind + "/" + c.id
		if c.value != nil {
			if c.kind == "global_rules" {
				if e = ledger.set(ctx, c.id, true); e != nil {
					return e
				}
			}
			if _, _, e = a.request(ctx, "PUT", path, c.value); e != nil {
				return e
			}
			fmt.Println("PUT", path)
		} else if c.exists {
			if _, _, e = a.request(ctx, "DELETE", path, nil); e != nil {
				return e
			}
			fmt.Println("DELETE", path)
		}
		if c.kind == "global_rules" && c.value == nil {
			if e = ledger.set(ctx, c.id, false); e != nil {
				return e
			}
		}
	}
	return nil
}
