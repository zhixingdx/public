package auth

import (
	"fmt"
	"strings"
	"sync"

	"github.com/go-kratos/kratos/v3/middleware"
	iam "github.com/zhixingdx/public/api/base/iam/v1"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/api/rpcclient"
	"github.com/zhixingdx/public/pkg/lang"
	"google.golang.org/grpc"
)

// SharedIAM 按规范化目标地址去重并共享进程内的 base-iam gRPC ClientConn，
// 使 Manage HTTP、Portal HTTP 与业务 Data 仓储指向同一 base-iam 地址时仅建立单条 HTTP/2 多路复用连接。
type SharedIAM struct {
	rootConf *config.Config
	mu       sync.Mutex
	conns    map[string]*grpc.ClientConn
	closed   bool
}

// NewSharedIAM 创建可由 Wire 直接注入并统一回收连接的 SharedIAM。
func NewSharedIAM(c *config.Config) (*SharedIAM, func()) {
	group := &SharedIAM{
		rootConf: c,
		conns:    make(map[string]*grpc.ClientConn, 2),
	}
	return group, group.Close
}

// Conn 获取或惰性创建指向指定 base-iam 端点的共享 *grpc.ClientConn。
func (g *SharedIAM) Conn(endpoint string) (*grpc.ClientConn, error) {
	addr := strings.TrimSpace(endpoint)
	if addr == "" {
		return nil, fmt.Errorf("base-iam 地址不能为空")
	}
	if g == nil {
		return rpcclient.ConnectWithConfig(addr, nil, "base-iam")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, fmt.Errorf("base-iam 连接组已关闭")
	}
	if conn, ok := g.conns[addr]; ok {
		return conn, nil
	}
	conn, err := rpcclient.ConnectWithConfig(addr, g.rootConf, "base-iam")
	if err != nil {
		return nil, err
	}
	g.conns[addr] = conn
	return conn, nil
}

// Middleware 复用共享连接创建员工身份鉴权中间件。
func (g *SharedIAM) Middleware(c *config.Auth, list *ListConf, l *lang.CommonLang) (middleware.Middleware, error) {
	if c == nil || c.Type != TypeIam || strings.TrimSpace(c.Addr) == "" {
		return nil, fmt.Errorf("平台 HTTP 须配置 IAM 认证地址")
	}
	conn, err := g.Conn(c.Addr)
	if err != nil {
		return nil, err
	}
	return NewAuthMiddlewareWithConn(c, conn, list, l)
}

// PortalPlusClient 复用共享连接创建 BaseIamPortalPlusClient（地址为空时返回 nil）。
func (g *SharedIAM) PortalPlusClient(endpoint string) (iam.BaseIamPortalPlusClient, error) {
	addr := strings.TrimSpace(endpoint)
	if addr == "" {
		return nil, nil
	}
	conn, err := g.Conn(addr)
	if err != nil {
		return nil, err
	}
	return iam.NewBaseIamPortalPlusClient(conn), nil
}

// ManagePlusClient 复用共享连接创建 BaseIamManagePlusClient（地址为空时返回 nil）。
func (g *SharedIAM) ManagePlusClient(endpoint string) (iam.BaseIamManagePlusClient, error) {
	addr := strings.TrimSpace(endpoint)
	if addr == "" {
		return nil, nil
	}
	conn, err := g.Conn(addr)
	if err != nil {
		return nil, err
	}
	return iam.NewBaseIamManagePlusClient(conn), nil
}

// Close 幂等关闭全部已打开的共享 base-iam 连接。
func (g *SharedIAM) Close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	conns := make([]*grpc.ClientConn, 0, len(g.conns))
	for _, conn := range g.conns {
		conns = append(conns, conn)
	}
	clear(g.conns)
	g.mu.Unlock()

	for _, conn := range conns {
		_ = conn.Close()
	}
}
