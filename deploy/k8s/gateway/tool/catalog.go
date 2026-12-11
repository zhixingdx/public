package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

//go:embed templates/*.json
var catalog embed.FS

var webObjectPrefix = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9._-]*(/[a-zA-Z0-9_-][a-zA-Z0-9._-]*)*$`)

type ruleTemplate struct {
	Resource   string
	Parameters object
	Value      object
}

func (spec ruleFile) expand(ns string, settings, runtime object) (change, error) {
	c := change{id: resourceID(ns, spec.ID), name: spec.Template, kind: spec.Resource}
	var t ruleTemplate
	switch spec.Template {
	case "":
		if !*spec.Enabled && c.kind == "" {
			c.kind = "routes"
		}
		if len(spec.Parameters) > 0 {
			return c, errors.New("原生规则使用 value 填写内容")
		}
	case "web", "micro":
		t.Resource = "routes"
	default:
		if !dnsLabel.MatchString(spec.Template) {
			return c, fmt.Errorf("无效模板名 %q", spec.Template)
		}
		raw, err := catalog.ReadFile("templates/" + spec.Template + ".json")
		if err != nil {
			return c, fmt.Errorf("未知模板 %q", spec.Template)
		}
		if err = json.Unmarshal(raw, &t); err != nil {
			return c, err
		}
	}
	if t.Resource != "" {
		if c.kind != "" && c.kind != t.Resource {
			return c, errors.New("resource 与模板类型不符")
		}
		c.kind = t.Resource
	}
	if c.kind != "routes" && c.kind != "global_rules" {
		return c, errors.New("需要 routes 或 global_rules 资源类型")
	}
	if !*spec.Enabled {
		return c, nil
	}
	if t.Value != nil {
		for k := range spec.Parameters {
			if _, ok := t.Parameters[k]; !ok {
				return c, fmt.Errorf("未知参数 parameters.%s", k)
			}
		}
		for k, def := range t.Parameters {
			v, ok := spec.Parameters[k]
			if !ok {
				v = def
			}
			if v == nil {
				return c, fmt.Errorf("缺少 parameters.%s", k)
			}
			resolved, err := resolve(v, settings)
			if err != nil {
				return c, err
			}
			t.Parameters[k] = resolved
		}
		scope := object{"parameters": t.Parameters, "runtime": runtime}
		if spec.Template == "web-s3" {
			host := str(t.Parameters, "originHost")
			if len(host) > 253 || !strings.Contains(host, ".") {
				return c, errors.New("parameters.originHost 需要完整的 S3 域名")
			}
			for _, label := range strings.Split(host, ".") {
				if len(label) > 63 || !dnsLabel.MatchString(label) {
					return c, errors.New("parameters.originHost 只接受域名")
				}
			}
			prefix := strings.Trim(str(t.Parameters, "prefix"), "/")
			if !webObjectPrefix.MatchString(prefix) {
				return c, errors.New("parameters.prefix 需要由安全的对象键路径段组成")
			}
			scope["assetTarget"] = "/" + prefix + "/$1"
			scope["indexTarget"] = "/" + prefix + "/index.html"
		}
		v, err := resolve(t.Value, scope)
		if err != nil {
			return c, err
		}
		c.value = v.(map[string]any)
	}
	if spec.Value != nil {
		v, err := resolve(spec.Value, settings)
		if err != nil {
			return c, err
		}
		var ok bool
		spec.Value, ok = v.(map[string]any)
		if !ok {
			return c, errors.New("value 需要 JSON 对象")
		}
	}
	switch {
	case spec.Template == "web" || spec.Template == "micro":
		v, err := serviceTemplate(spec, ns, settings)
		if err != nil {
			return c, err
		}
		c.value = v
	case c.value != nil:
		merge(c.value, spec.Value)
	case spec.Value != nil:
		// 复制根对象，以免补充 ID 时修改共享设置。
		c.value = object{}
		merge(c.value, spec.Value)
	default:
		return c, errors.New("启用的原生规则需要 value")
	}
	return c, nil
}
