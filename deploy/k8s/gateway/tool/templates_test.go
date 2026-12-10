package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMicroTemplate(t *testing.T) {
	dir := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("UPSTREAM_SERVICE", "base-crdt")
	write("rules.json", `{"settings":{"domains":["api.example.com"]},"rules":[{"id":"crdt","enabled":true,"template":"micro","parameters":{"service":{"$env":"UPSTREAM_SERVICE"},"hosts":{"$ref":"domains"},"port":8000,"uri":"/api/crdt/*","websocket":true},"value":{"upstream":{"timeout":{"send":45}}}}]}`)
	plan, err := loadPlan(dir, "dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := plan[0]
	if c.id != "dev.crdt" || c.value["enable_websocket"] != true || items(field(c.value, "upstream"), "nodes")[0]["host"] != "base-crdt.dev.svc.cluster.local" {
		t.Fatal(c)
	}
	to := field(c.value, "upstream", "timeout")
	if to["read"] != 3600 || to["send"] != float64(45) {
		t.Fatal(to)
	}
	write("rules.json", `{"rules":[{"id":"crdt","enabled":false,"template":"micro"}]}`)
	plan, err = loadPlan(dir, "dev", nil)
	if err != nil || plan[0].id != c.id || plan[0].value != nil {
		t.Fatal(plan, err)
	}
	if resourceID(strings.Repeat("a", 63), "canonical-www") == resourceID(strings.Repeat("a", 62)+"b", "canonical-www") || len(resourceID(strings.Repeat("a", 63), "canonical-www")) > 64 {
		t.Fatal("命名空间 ID 无效")
	}
}
func TestExistingDisk(t *testing.T) {
	var pvcs []object
	for _, name := range []string{"0", "1", "2"} {
		pvcs = append(pvcs, object{"metadata": object{"name": "data-gateway-etcd-" + name}, "status": object{"phase": "Bound"}, "spec": object{"storageClassName": "disk"}})
	}
	if got, e := existingStorage(nil, pvcs, ""); e != nil || got != "disk" {
		t.Fatal(got, e)
	}
	if _, e := existingStorage(nil, pvcs, "another"); e == nil {
		t.Fatal("已有数据不能静默换盘")
	}
}
