package tenantvalidity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	kh "github.com/go-kratos/kratos/v3/transport/http"
	pb "github.com/zhixingdx/public/api/base/subscription/v1"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/api/rpcclient"
	"github.com/zhixingdx/public/pkg/lang"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/secret/credentialref"
	"github.com/zhixingdx/public/pkg/tenanttoken"
	"golang.org/x/time/rate"
)

// Attach 只挂载到服务显式指定的一个 HTTP 监听器，调用方传入编译期 PB 操作常量。
// 关闭时不加载密钥、不建立连接，也不改变原有中间件链。
func Attach(c *config.Config, srv *kh.Server, listener *config.ServerItem, common *lang.CommonLang, exemptOperations ...string) error {
	return AttachWithContinuity(c, srv, listener, common, nil, exemptOperations...)
}

// AttachWithContinuity 对指定操作仍查期限，仅放行自然到期。完全豁免和到期收尾分开登记。
func AttachWithContinuity(c *config.Config, srv *kh.Server, listener *config.ServerItem, common *lang.CommonLang, afterExpiry []string, exemptOperations ...string) error {
	if c.GetTenantValidity().GetDisabled() {
		return nil
	}
	g, closeConn, err := newGate(c, listenerName(c.GetServer(), listener), common)
	if err != nil {
		return err
	}
	g.afterExpiry = append([]string(nil), afterExpiry...)
	srv.Use("/*", g.middleware(c.GetTenantValidity().GetMode(), exemptOperations...))
	srv.RegisterOnShutdown(closeConn)
	return nil
}

// 部分服务克隆监听器配置后再关闭日志，克隆对象按监听地址归类。
// 此处只生成指标标签，绝不能据此决定豁免操作或是否启用。
func listenerName(server *config.Server, listener *config.ServerItem) string {
	if listener == nil {
		return "http"
	}
	manage, portal := server.GetHttpManage(), server.GetHttpPortal()
	match := func(item *config.ServerItem) bool {
		return listener.Addr != "" && listener.Addr == item.GetAddr() && listener.Network == item.GetNetwork()
	}
	switch {
	case listener == manage:
		return "manage"
	case listener == portal:
		return "portal"
	case match(manage) && !match(portal):
		return "manage"
	case match(portal) && !match(manage):
		return "portal"
	default:
		return "http"
	}
}

func newGate(c *config.Config, listener string, common *lang.CommonLang) (*gate, func(), error) {
	cfg := c.GetTenantValidity()
	switch cfg.GetMode() {
	case "", "local", "header", "cookie":
	default:
		return nil, nil, errors.New("tenantValidity.mode 仅支持 local、header 或 cookie")
	}
	ttl := cfg.GetTtlSeconds()
	if ttl == 0 {
		ttl = tenanttoken.Lifetime
	}
	if ttl > tenanttoken.Lifetime {
		return nil, nil, fmt.Errorf("tenantValidity.ttlSeconds 最大为 %d 秒", tenanttoken.Lifetime)
	}
	switch strings.ToLower(strings.TrimSpace(c.GetServer().GetEnv())) {
	// Helm 使用完整命名空间作为 server.env，保留原标识供审计使用。
	case "prod", "production", "prod-base", "production-base", "prod-shared", "production-shared":
		if c.GetGrpcClientTLS() == nil {
			return nil, nil, errors.New("生产环境启用 tenantValidity 需要 grpcClientTLS")
		}
	}
	addr := strings.TrimSpace(c.GetServices()["base-subscription"])
	project := c.GetProject()
	if addr == "" || project == "" || strings.TrimSpace(project) != project {
		return nil, nil, errors.New("租户有效期校验需要顶层 project 和 services.base-subscription")
	}
	var keys *tenanttoken.Verifier
	var tokenTTL uint32
	if listener != "device" && (cfg.GetMode() == "header" || cfg.GetMode() == "cookie") {
		// 仅在使用 JWT 的入口装配时解析，关闭校验或本地模式不读取凭据。
		raw, err := credentialref.ExpandInlineValue(cfg.GetKey())
		if err != nil {
			return nil, nil, fmt.Errorf("解析 tenantValidity.key: %w", err)
		}
		keys, err = tenanttoken.LoadVerifier(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("加载 tenantValidity.key: %w", err)
		}
		tokenTTL = ttl
	}
	conn, err := rpcclient.ConnectWithConfig(addr, c, "base-subscription")
	if err != nil {
		return nil, nil, err
	}
	client := pb.NewBaseSubscriptionPortalPlusClient(conn)
	if common == nil {
		common = lang.NewCommonLang(c.GetCommonLangs(), log.DefaultLogger)
	}
	g := &gate{
		common:  common,
		metrics: newMetrics(listener, cfg.GetObserveOnly()),
		project: project, observe: cfg.GetObserveOnly(), keys: keys, ttlSeconds: int64(ttl),
		device: listener == "device",
		issue: func(ctx context.Context, realm string) (*pb.IssueTenantValidityReply, error) {
			return client.IssueTenantValidity(ctx, &pb.IssueTenantValidityRequest{Realm: realm, Project: project, TokenTTLSeconds: tokenTTL})
		},
	}
	if g.observe {
		g.samples = rate.NewLimiter(5, 5)
	}
	release := func() {}
	if keys == nil && !g.device {
		g.calls, release = acquireLocal(c)
	} else {
		g.calls = newIssueGroup()
	}
	return g, func() { release(); _ = conn.Close() }, nil
}

// 同一服务装配时的 Manage、Portal 共享在途任务和状态，白名单仍由各入口单独声明。
// 生命周期跟随该服务配置实例，最后一个监听器关闭后释放，设备不共享这份状态。
type localPool struct {
	calls *issueGroup
	users int
}

var localPools = struct {
	sync.Mutex
	pools map[*config.Config]*localPool
}{pools: map[*config.Config]*localPool{}}

func acquireLocal(c *config.Config) (*issueGroup, func()) {
	localPools.Lock()
	pool := localPools.pools[c]
	if pool == nil {
		pool = &localPool{calls: newIssueGroup()}
		localPools.pools[c] = pool
	}
	pool.users++
	localPools.Unlock()
	return pool.calls, sync.OnceFunc(func() {
		localPools.Lock()
		defer localPools.Unlock()
		pool.users--
		if pool.users == 0 {
			delete(localPools.pools, c)
		}
	})
}
