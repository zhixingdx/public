package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go.yaml.in/yaml/v3"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (c cluster) install(ctx context.Context, args []string) error {
	chart := textEnv("GATEWAY_CHART", "deploy/k8s/gateway")
	tmp, e := os.MkdirTemp("", "gateway-values-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	target := []string{"--kubeconfig", c.config, "-n", c.ns}
	release, e := command(ctx, nil, "helm", append([]string{"list", "--filter", "^gateway$", "-q"}, target...)...)
	if e != nil {
		return e
	}
	var values []string
	if strings.TrimSpace(string(release)) == "gateway" {
		prev, e := command(ctx, nil, "helm", append([]string{"get", "values", "gateway", "-o", "json"}, target...)...)
		if e != nil {
			return e
		}
		// 只继承 Helm 用户配置。
		path := filepath.Join(tmp, "previous.json")
		if e = os.WriteFile(path, prev, 0600); e != nil {
			return e
		}
		values = []string{"-f", path}
	}
	for len(args) > 0 {
		if len(args) < 2 {
			return errors.New("Helm 参数需要值")
		}
		flag, v := args[0], args[1]
		args = args[2:]
		switch flag {
		case "-f", "--values", "--set", "--set-string", "--set-json":
		default:
			return fmt.Errorf("未知 Helm 参数 %s", flag)
		}
		if (flag == "-f" || flag == "--values") && v == "-" {
			v = filepath.Join(tmp, "stdin.yaml")
			if _, e = os.Stat(v); os.IsNotExist(e) {
				b, e := io.ReadAll(os.Stdin)
				if e != nil {
					return e
				}
				if e = os.WriteFile(v, b, 0600); e != nil {
					return e
				}
			}
		}
		values = append(values, flag, v)
	}
	preview := append([]string{"install", "gateway", chart, "--dry-run=client", "-o", "json"}, target...)
	preview = append(preview, "-f", filepath.Join(chart, "values.yaml"))
	preview = append(preview, values...)
	b, e := command(ctx, nil, "helm", preview...)
	if e != nil {
		return e
	}
	var releaseInfo struct {
		Config   object
		Manifest string
	}
	if e = json.Unmarshal(b, &releaseInfo); e != nil {
		return e
	}
	configMap := str(field(releaseInfo.Config, "rules"), "existingConfigMap")
	if configMap != "" {
		cm, e := c.get(ctx, "configmap", configMap)
		if e != nil {
			return e
		}
		if cm == nil {
			return fmt.Errorf("请先在 %s 创建环境 ConfigMap %s", c.ns, configMap)
		}
	}
	dec := yaml.NewDecoder(strings.NewReader(releaseInfo.Manifest))
	var spec object
	for {
		var o object
		e = dec.Decode(&o)
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if str(o, "kind") == "StatefulSet" && str(field(o, "metadata"), "name") == "gateway-etcd" {
			spec = field(o, "spec")
			break
		}
	}
	if spec == nil {
		return errors.New("Chart 缺少 etcd StatefulSet")
	}
	storage, e := c.storage(ctx, spec)
	if e != nil {
		return e
	}
	upgrade := append([]string{"upgrade", "--install", "gateway", chart, "--reset-values", "--wait", "--timeout", "10m"}, target...)
	upgrade = append(upgrade, values...)
	upgrade = append(upgrade, "--set-string", "store.storageClass="+storage)
	out, e := command(ctx, nil, "helm", upgrade...)
	if e != nil {
		return e
	}
	fmt.Print(string(out))
	if configMap != "" {
		return c.applyJob(ctx)
	}
	return nil
}
func (c cluster) applyJob(ctx context.Context) error {
	const name = "gateway-rules-apply"
	old, e := c.get(ctx, "job", name)
	if e != nil {
		return e
	}
	if old != nil {
		owned := false
		for _, r := range items(field(old, "metadata"), "ownerReferences") {
			if str(r, "kind") == "CronJob" && str(r, "name") == "gateway-rules" {
				owned = true
			}
		}
		if !owned || jobState(old) == "" {
			return errors.New("同名 Job 正在执行或属于其他任务")
		}
		raw, _ := json.Marshal(object{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Background", "preconditions": object{"uid": str(field(old, "metadata"), "uid")}})
		if _, e = c.kubectl(ctx, bytes.NewReader(raw), "delete", "--raw", "/apis/batch/v1/namespaces/"+c.ns+"/jobs/"+name, "-f", "-"); e != nil {
			return e
		}
	}
	if _, e = c.kubectl(ctx, nil, "create", "job", name, "--from=cronjob/gateway-rules"); e != nil {
		return e
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		j, e := c.get(wait, "job", name)
		if e != nil {
			return e
		}
		if state := jobState(j); state != "" {
			out, err := c.kubectl(ctx, nil, "logs", "job/"+name)
			fmt.Print(string(out))
			if state == "Failed" {
				return errors.New("规则 Job 执行失败")
			}
			return err
		}
		select {
		case <-wait.Done():
			return wait.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
func jobState(o object) string {
	for _, c := range items(field(o, "status"), "conditions") {
		t := str(c, "type")
		if str(c, "status") == "True" && (t == "Complete" || t == "Failed") {
			return t
		}
	}
	return ""
}
