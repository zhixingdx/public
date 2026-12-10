package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
)

func render(args []string) error {
	f := flag.NewFlagSet("render", flag.ContinueOnError)
	dir := f.String("dir", ".", "规则目录")
	ns := f.String("namespace", os.Getenv("GATEWAY_NAMESPACE"), "命名空间")
	if e := f.Parse(args); e != nil {
		return e
	}
	runtime, e := adminRuntime(os.Getenv("ADMIN_HOST"), os.Getenv("ADMIN_PORT"))
	if e != nil {
		return e
	}
	plan, e := loadPlan(*dir, *ns, runtime)
	if e != nil {
		return e
	}
	linkPreflight(plan)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	for _, c := range plan {
		method := "DELETE"
		if c.value != nil {
			method = "PUT"
		}
		if e = enc.Encode(object{"method": method, "path": fmt.Sprintf("/apisix/admin/%s/%s", c.kind, c.id), "value": c.value}); e != nil {
			return e
		}
	}
	return nil
}
