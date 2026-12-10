package main

import (
	"errors"
	"fmt"
	"strings"
)

// Web 默认转发整站，Micro 显式声明 API 路径；value 可覆盖原生字段，数组整体替换。
func serviceTemplate(spec ruleFile, ns string, settings object) (object, error) {
	args, err := resolve(spec.Parameters, settings)
	if err != nil {
		return nil, err
	}
	p, _ := args.(map[string]any)
	for k := range p {
		switch k {
		case "service", "port", "hosts", "uri", "websocket", "scheme":
		default:
			return nil, fmt.Errorf("未知模板参数 %s", k)
		}
	}
	svc := str(p, "service")
	if svc == "" {
		return nil, errors.New("需要 parameters.service")
	}
	if !strings.Contains(svc, ".") {
		domain := str(settings, "clusterDomain")
		if domain == "" {
			domain = "cluster.local"
		}
		svc += "." + ns + ".svc." + domain
	}
	port, ok := p["port"].(float64)
	if !ok || port < 1 || port > 65535 || float64(int(port)) != port {
		return nil, errors.New("需要有效的 Service 端口")
	}
	uri := str(p, "uri")
	if uri == "" {
		if spec.Template == "micro" {
			return nil, errors.New("Micro 需要显式配置 API 路径")
		}
		uri = "/*"
	}
	hosts, _ := p["hosts"].([]any)
	if len(hosts) == 0 {
		return nil, errors.New("需要配置模板 hosts")
	}
	scheme := str(p, "scheme")
	if scheme == "" {
		scheme = "http"
	}
	timeout := object{"connect": 36, "send": 36, "read": 60}
	v := object{"hosts": hosts, "uri": uri, "upstream": object{"type": "roundrobin", "scheme": scheme, "timeout": timeout, "nodes": []any{object{"host": svc, "port": port, "weight": 1}}}}
	if spec.Template == "micro" {
		v["priority"] = 10
	}
	if p["websocket"] == true {
		v["enable_websocket"] = true
		timeout["send"] = 60
		timeout["read"] = 3600
	}
	merge(v, spec.Value)
	return v, nil
}
func merge(base, over object) {
	for k, v := range over {
		a, aok := base[k].(map[string]any)
		b, bok := v.(map[string]any)
		if aok && bok {
			merge(a, b)
		} else {
			base[k] = v
		}
	}
}
