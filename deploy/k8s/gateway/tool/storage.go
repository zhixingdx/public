package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

func storageClass(classes []object, requested string) (object, error) {
	var defaults []object
	var names []string
	for _, c := range classes {
		m := field(c, "metadata")
		name := str(m, "name")
		names = append(names, name)
		if requested != "" && name == requested {
			return c, nil
		}
		a := field(m, "annotations")
		if str(a, "storageclass.kubernetes.io/is-default-class") == "true" || str(a, "storageclass.beta.kubernetes.io/is-default-class") == "true" {
			defaults = append(defaults, c)
		}
	}
	if requested == "" {
		if len(defaults) == 1 {
			return defaults[0], nil
		}
		if len(classes) == 1 {
			return classes[0], nil
		}
	}
	return nil, fmt.Errorf("无法选择 StorageClass %q，可选 %s；用 --set-string store.storageClass 指定", requested, strings.Join(names, "、"))
}
func claimSpec(sts object) object {
	for _, v := range items(sts, "volumeClaimTemplates") {
		if str(field(v, "metadata"), "name") == "data" {
			return field(v, "spec")
		}
	}
	return nil
}

var claimName = regexp.MustCompile(`^data-gateway-etcd-[0-9]+$`)

func existingStorage(sts object, claims []object, requested string) (string, error) {
	names := map[string]bool{}
	classes := map[string]bool{}
	for _, p := range claims {
		m := field(p, "metadata")
		name := str(m, "name")
		phase := str(field(p, "status"), "phase")
		if m["deletionTimestamp"] != nil || phase == "Lost" || (sts == nil && phase != "Bound") {
			return "", fmt.Errorf("PVC %s 尚未就绪", name)
		}
		names[name] = true
		classes[str(field(p, "spec"), "storageClassName")] = true
	}
	if sts == nil && (!names["data-gateway-etcd-0"] || !names["data-gateway-etcd-1"] || !names["data-gateway-etcd-2"] || len(names) != 3) {
		return "", errors.New("恢复需要三个已绑定的 etcd PVC")
	}
	template := str(claimSpec(field(sts, "spec")), "storageClassName")
	if template != "" {
		classes[template] = true
	}
	if len(classes) != 1 || classes[""] || (requested != "" && !classes[requested]) {
		return "", errors.New("现有 etcd 卷的存储类不确定或与请求不匹配")
	}
	if sts != nil {
		return template, nil
	}
	for k := range classes {
		return k, nil
	}
	return "", errors.New("缺少存储类")
}
func (c cluster) storage(ctx context.Context, spec object) (string, error) {
	for _, name := range []string{"certificates.cert-manager.io", "issuers.cert-manager.io"} {
		v, e := c.get(ctx, "crd", name)
		if e != nil {
			return "", e
		}
		if v == nil {
			return "", errors.New("目标集群缺少 cert-manager")
		}
	}
	claim := claimSpec(spec)
	if claim == nil {
		return "", errors.New("缺少 etcd data 卷模板")
	}
	requested := str(claim, "storageClassName")
	sts, e := c.get(ctx, "statefulset", "gateway-etcd")
	if e != nil {
		return "", e
	}
	pvcs, e := c.get(ctx, "pvc", "")
	if e != nil {
		return "", e
	}
	var claims []object
	for _, p := range items(pvcs, "items") {
		if claimName.MatchString(str(field(p, "metadata"), "name")) {
			claims = append(claims, p)
		}
	}
	if sts != nil || len(claims) > 0 {
		return existingStorage(sts, claims, requested)
	}
	list, e := c.get(ctx, "storageclass", "")
	if e != nil {
		return "", e
	}
	sc, e := storageClass(items(list, "items"), requested)
	if e != nil {
		return "", e
	}
	name := str(field(sc, "metadata"), "name")
	if str(sc, "provisioner") == "kubernetes.io/no-provisioner" {
		return "", errors.New("静态存储类需要预先绑定三个 PVC")
	}
	pod := field(spec, "template", "spec")
	nodes, e := c.get(ctx, "node", "")
	if e != nil {
		return "", e
	}
	pools := map[string]object{}
	for _, n := range items(nodes, "items") {
		ready := false
		for _, v := range items(field(n, "status"), "conditions") {
			if str(v, "type") == "Ready" && str(v, "status") == "True" {
				ready = true
			}
		}
		ns := field(n, "spec")
		if !ready || ns["unschedulable"] == true {
			continue
		}
		blocked := false
		for _, t := range items(ns, "taints") {
			if str(t, "effect") == "NoSchedule" || str(t, "effect") == "NoExecute" {
				blocked = true
			}
		}
		sel := object{}
		labels := field(n, "metadata", "labels")
		for k, v := range field(pod, "nodeSelector") {
			sel[k] = v
			if labels[k] != v {
				blocked = true
			}
		}
		if blocked {
			continue
		}
		parts := []string{}
		for _, k := range []string{"topology.kubernetes.io/zone", "node.kubernetes.io/instance-type"} {
			if labels[k] != nil {
				sel[k] = labels[k]
			}
			parts = append(parts, str(labels, k))
		}
		pools[strings.Join(parts, "/")] = sel
	}
	if len(pools) == 0 {
		return "", errors.New("没有适合 etcd 的就绪节点")
	}
	ns, e := c.get(ctx, "namespace", c.ns)
	if e != nil {
		return "", e
	}
	if ns == nil {
		if _, e = c.kubectl(ctx, nil, "create", "namespace", c.ns); e != nil {
			return "", e
		}
	}
	pv, e := c.get(ctx, "pv", "")
	if e != nil {
		return "", e
	}
	clone := str(sc, "reclaimPolicy") == "Retain"
	for _, v := range items(pv, "items") {
		s := field(v, "spec")
		if str(s, "storageClassName") == name && s["claimRef"] == nil {
			clone = true
		}
	}
	return c.probePools(ctx, sc, name, clone, claim, pod, pools)
}
func unique(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s%x", prefix, b)
}
func (c cluster) cleanup(kind, id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, e := c.kubectl(ctx, nil, "delete", kind, "-l", "gateway-storage-probe-id="+id, "--timeout=110s")
	return e
}
func (c cluster) probePools(ctx context.Context, sc object, name string, clone bool, claim, pod object, pools map[string]object) (selected string, err error) {
	probeClass := name
	if clone {
		probeClass = unique("gateway-probe-")
		defer func() { err = errors.Join(err, c.cleanup("storageclass", probeClass)) }()
		sc["metadata"] = object{"name": probeClass, "labels": object{"gateway-storage-probe-id": probeClass}}
		sc["reclaimPolicy"] = "Delete"
		if e := c.create(ctx, sc); e != nil {
			return "", e
		}
	}
	keys := make([]string, 0, len(pools))
	for k := range pools {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if e := c.probeMount(ctx, probeClass, claim, pod, pools[k]); e != nil {
			return "", e
		}
	}
	return name, nil
}
func (c cluster) probeMount(ctx context.Context, class string, claim, pod, selector object) (err error) {
	name := unique("gateway-storage-")
	meta := object{"name": name, "labels": object{"gateway-storage-probe-id": name, "app.kubernetes.io/managed-by": "gateway-storage-probe"}}
	defer func() { err = errors.Join(err, c.cleanup("pod,pvc", name)) }()
	claim["storageClassName"] = class
	fmt.Fprintln(os.Stderr, "试挂", class, selector)
	if e := c.create(ctx, object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": meta, "spec": claim}); e != nil {
		return e
	}
	pvc, e := c.get(ctx, "pvc", name)
	if e != nil {
		return e
	}
	meta["ownerReferences"] = []any{object{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "name": name, "uid": str(field(pvc, "metadata"), "uid")}}
	containers := items(pod, "containers")
	if len(containers) == 0 {
		return errors.New("etcd 模板没有容器")
	}
	ctr := object{"name": "probe", "image": textEnv("GATEWAY_PROBE_IMAGE", "busybox:1.37.0"), "imagePullPolicy": "IfNotPresent", "securityContext": containers[0]["securityContext"],
		"command": []string{"sh", "-ec", `p=/disk/$1; mkdir "$p"; echo "$1" > "$p/value"; sync; test "$(cat "$p/value")" = "$1"; rm -r "$p"`, "probe", name}, "volumeMounts": []any{object{"name": "data", "mountPath": "/disk"}}}
	ps := object{"restartPolicy": "Never", "automountServiceAccountToken": false, "nodeSelector": selector, "securityContext": pod["securityContext"], "containers": []any{ctr}, "volumes": []any{object{"name": "data", "persistentVolumeClaim": object{"claimName": name}}}}
	if v := pod["imagePullSecrets"]; v != nil {
		ps["imagePullSecrets"] = v
	}
	if e = c.create(ctx, object{"apiVersion": "v1", "kind": "Pod", "metadata": meta, "spec": ps}); e != nil {
		return e
	}
	until := time.Now().Add(3 * time.Minute)
	for time.Now().Before(until) {
		p, e := c.get(ctx, "pod", name)
		if e != nil {
			return e
		}
		status := field(p, "status")
		if str(status, "phase") == "Succeeded" {
			return nil
		}
		if str(status, "phase") == "Failed" {
			break
		}
		for _, ct := range items(status, "containerStatuses") {
			why := str(field(ct, "state", "waiting"), "reason")
			if why == "ErrImagePull" || why == "ImagePullBackOff" {
				return errors.New("试盘镜像不可达，可设置 GATEWAY_PROBE_IMAGE")
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	events, _ := c.kubectl(ctx, nil, "get", "events", "--field-selector", "involvedObject.name="+name+",type=Warning", "-o", "custom-columns=原因:.reason,消息:.message")
	return fmt.Errorf("存储类 %s 未通过读写验证：%s", class, events)
}
