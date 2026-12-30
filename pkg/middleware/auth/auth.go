// Package auth 定义平台员工认证中间件与白名单装配。
package auth

import (
	"fmt"
	"strings"

	"github.com/go-kratos/kratos/v3/middleware"
	iam "github.com/zhixingdx/public/api/base/iam/v1"
	"github.com/zhixingdx/public/api/config/v1"
	"github.com/zhixingdx/public/api/rpcclient"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
)

// ListConf 白名单和灰名单配置，用于配置不需要认证或特殊处理的路径。
type ListConf struct {
	CombinedOperations []string // 只对明确登记的普通员工操作合并认证与授权
	White              []string // 白名单路径 - 完全跳过认证
	Gray               []string // 灰名单路径 - 可选认证并跳过权限检查
	PermissionWhite    []string // 权限白名单 - 跳过权限检查
}

const TypeIam = "iam"

// NewAuthMiddlewareWithConfig 基于服务全局配置创建员工身份鉴权中间件，自动启用 grpcClientTls、注入本服务标识并返回连接回收函数。
func NewAuthMiddlewareWithConfig(c *config.Auth, rootConf *config.Config, list *ListConf, l *lang.CommonLang) (middleware.Middleware, func(), error) {
	if c == nil || c.Type != TypeIam || strings.TrimSpace(c.Addr) == "" {
		return nil, nil, fmt.Errorf("平台 HTTP 须配置 IAM 认证地址")
	}
	conn, err := rpcclient.ConnectWithConfig(c.Addr, rootConf, "base-iam")
	if err != nil {
		return nil, nil, err
	}
	mw, err := NewAuthMiddlewareWithConn(c, conn, list, l)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return mw, func() { _ = conn.Close() }, nil
}

// NewAuthMiddlewareWithConn 复用已有 base-iam gRPC 连接创建员工身份鉴权中间件，避免同服务多监听器或与业务层重复建连。
func NewAuthMiddlewareWithConn(c *config.Auth, conn *grpc.ClientConn, list *ListConf, l *lang.CommonLang) (middleware.Middleware, error) {
	if c == nil || c.Type != TypeIam || strings.TrimSpace(c.Addr) == "" {
		return nil, fmt.Errorf("平台 HTTP 须配置 IAM 认证地址")
	}
	if conn == nil {
		return nil, fmt.Errorf("IAM 认证连接不能为空")
	}
	restrictedTenantID := strings.TrimSpace(c.TenantId)
	if restrictedTenantID != "" && !meta.ValidTenantID(restrictedTenantID) {
		return nil, fmt.Errorf("IAM 认证配置的 tenantID 非法")
	}
	if list == nil {
		list = new(ListConf)
	}
	client := iam.NewIamInternalServiceClient(conn)
	return staffMiddleware(client.AuthorizeStaffOperation, list.CombinedOperations, restrictedTenantID, client.GetStaffInfo, client.CheckStaffPermission, list.White, list.Gray, list.PermissionWhite, l), nil
}
