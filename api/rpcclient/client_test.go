package rpcclient

import (
	"context"
	"net"
	"testing"

	kratosmetadata "github.com/go-kratos/kratos/v3/metadata"
	"github.com/zhixingdx/public/api/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	grpcmd "google.golang.org/grpc/metadata"
)

func TestDialStaysIdleUntilFirstRPCAndPropagatesMetadata(t *testing.T) {
	// 先创建指向尚未启动监听端点的连接，确保初始化期保持 IDLE 而不触发抢跑建连与负缓存。
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate port: %v", err)
	}
	addr := probeLn.Addr().String()
	_ = probeLn.Close()

	conn, err := ConnectWithConfig(addr, &config.Config{
		Server: &config.Server{Name: "base-user"},
	}, "base-audit")
	if err != nil {
		t.Fatalf("ConnectWithConfig: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if state := conn.GetState(); state != connectivity.Idle {
		t.Fatalf("expected Idle state before first RPC, got %v", state)
	}

	var gotServiceIDs, gotTenantIDs []string
	srv := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if md, ok := grpcmd.FromIncomingContext(ctx); ok {
			gotServiceIDs = append([]string(nil), md.Get(serviceIDHeader)...)
			gotTenantIDs = append([]string(nil), md.Get("x-md-global-tenantid")...)
		}
		return handler(ctx, req)
	}))
	grpc_health_v1.RegisterHealthServer(srv, health.NewServer())

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen allocated port: %v", err)
	}
	defer srv.Stop()
	go func() { _ = srv.Serve(ln) }()

	// 模拟多跳调用链：入站 ServerContext 已含上游 shared-review 的 x-md-global-service-id，
	// 出站必须剥离上游标识并替换为当前服务 base-user 的单值身份，不得叠加成多值。
	ctx := kratosmetadata.NewServerContext(context.Background(), kratosmetadata.New(map[string][]string{
		"x-md-global-tenantid":   {"1000"},
		"x-md-global-service-id": {"shared-review"},
	}))
	client := grpc_health_v1.NewHealthClient(conn)
	resp, err := client.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	if err != nil {
		t.Fatalf("Health.Check failed: %v", err)
	}
	if resp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Fatalf("unexpected health status: %v", resp.GetStatus())
	}
	if len(gotServiceIDs) != 1 || gotServiceIDs[0] != "base-user" {
		t.Fatalf("expected single hop caller base-user, got %v", gotServiceIDs)
	}
	if len(gotTenantIDs) != 1 || gotTenantIDs[0] != "1000" {
		t.Fatalf("expected propagated tenant [1000], got %v", gotTenantIDs)
	}
}
