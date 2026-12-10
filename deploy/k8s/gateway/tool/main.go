package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

type object = map[string]any

func field(o object, keys ...string) object {
	for _, key := range keys {
		o, _ = o[key].(map[string]any)
	}
	return o
}
func str(o object, key string) string { s, _ := o[key].(string); return s }
func items(o object, key string) []object {
	a, _ := o[key].([]any)
	out := make([]object, 0, len(a))
	for _, v := range a {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
func textEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
func command(ctx context.Context, in io.Reader, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = in
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", bin, args[0], err)
	}
	return out, nil
}

type cluster struct{ config, ns string }

func (c cluster) kubectl(ctx context.Context, in io.Reader, args ...string) ([]byte, error) {
	flags := []string{"--kubeconfig", c.config, "-n", c.ns, "--request-timeout=25s"}
	return command(ctx, in, "kubectl", append(flags, args...)...)
}
func (c cluster) get(ctx context.Context, kind, name string) (object, error) {
	args := []string{"get", kind}
	if name != "" {
		args = append(args, name, "--ignore-not-found")
	}
	args = append(args, "-o", "json")
	b, e := c.kubectl(ctx, nil, args...)
	if e != nil || len(b) == 0 {
		return nil, e
	}
	var o object
	e = json.Unmarshal(b, &o)
	return o, e
}
func (c cluster) create(ctx context.Context, o object) error {
	b, e := json.Marshal(o)
	if e != nil {
		return e
	}
	_, e = c.kubectl(ctx, strings.NewReader(string(b)), "create", "-f", "-")
	return e
}
func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "render" {
		return render(args[1:])
	}
	if len(args) > 0 && args[0] == "sync" {
		return syncRules(ctx, args[1:])
	}
	if len(args) < 2 {
		return errors.New("用法：gateway install <kubeconfig> [Helm 参数] 或 gateway apply <kubeconfig>")
	}
	k, e := filepath.Abs(args[1])
	if e != nil {
		return e
	}
	if _, e = os.Stat(k); e != nil {
		return e
	}
	c := cluster{k, textEnv("GATEWAY_NAMESPACE", "gateway")}
	switch args[0] {
	case "apply":
		return c.applyJob(ctx)
	case "install":
		return c.install(ctx, args[2:])
	default:
		return fmt.Errorf("未知命令 %s", args[0])
	}
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := run(ctx, os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
