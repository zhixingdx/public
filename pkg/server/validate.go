package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/zhixingdx/public/api/config/v1"
)

type validateOptions struct {
	workloadBindings       map[string]string
	allowedScopes          []string
	allowRequestLog        bool
	allowDataTrace         bool
	allowEmptyManageTenant bool
}

// ValidateOption 配置启动期平台安全与监听器预检项。
type ValidateOption func(*validateOptions)

// WithAllowedScopes 限制 server.scope 允许的取值集合（默认要求 "platform"）。
func WithAllowedScopes(scopes ...string) ValidateOption {
	return func(o *validateOptions) {
		o.allowedScopes = scopes
	}
}

// WithAllowRequestLog 允许调试环境显式开启监听器请求正文日志（默认禁止）。
func WithAllowRequestLog() ValidateOption {
	return func(o *validateOptions) {
		o.allowRequestLog = true
	}
}

// WithAllowDataTrace 允许调试环境开启数据库或 Redis 原始语句追踪（默认禁止）。
func WithAllowDataTrace() ValidateOption {
	return func(o *validateOptions) {
		o.allowDataTrace = true
	}
}

// WithAllowEmptyManageTenantID 允许不走平台单租户 IAM 管理端限定的特殊监听器跳过 manageAuth.tenantId 必填校验。
func WithAllowEmptyManageTenantID() ValidateOption {
	return func(o *validateOptions) {
		o.allowEmptyManageTenant = true
	}
}

// WithValidatedWorkloadBindings 在统一预检时核对与监听器相同的逐证书绑定。
func WithValidatedWorkloadBindings(bindings map[string]string) ValidateOption {
	return func(o *validateOptions) { o.workloadBindings = bindings }
}

// ValidateConfig 统一预检服务作用域、禁开请求/SQL/Redis 明文追踪日志、禁止 HTTP 误配 mTLS、管理端租户限定及 gRPC 双向 TLS 证书可读性。
func ValidateConfig(c *config.Config, opts ...ValidateOption) error {
	if c == nil {
		return errors.New("服务配置不能为空")
	}
	cfg := validateOptions{
		allowedScopes: []string{"platform"},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	srv := c.GetServer()
	if len(cfg.allowedScopes) > 0 {
		scope := strings.TrimSpace(srv.GetScope())
		if !slices.Contains(cfg.allowedScopes, scope) {
			return fmt.Errorf("server.scope=%q 不在允许范围 %v 内", scope, cfg.allowedScopes)
		}
	}

	grpcItem := srv.GetGrpc()
	manageItem := srv.GetHttpManage()
	portalItem := srv.GetHttpPortal()
	if !cfg.allowRequestLog {
		for _, listener := range []*config.ServerItem{grpcItem, manageItem, portalItem} {
			if listener.GetIsLog() {
				return errors.New("监听端口必须关闭请求正文日志（isLog）")
			}
		}
	}
	for _, httpItem := range []*config.ServerItem{manageItem, portalItem} {
		if httpItem.GetMtls() != nil {
			return errors.New("mtls 仅用于内网 server.grpc")
		}
		if httpItem.GetAccess() != nil {
			return errors.New("access 仅用于内网 server.grpc")
		}
	}
	if !cfg.allowEmptyManageTenant &&
		strings.TrimSpace(manageItem.GetAddr()) != "" &&
		strings.TrimSpace(c.GetManageAuth().GetType()) == "iam" &&
		strings.TrimSpace(c.GetManageAuth().GetTenantId()) == "" {
		return errors.New("启用 IAM 管理端鉴权时必须配置 manageAuth.tenantId")
	}
	if grpcItem.GetAddr() != "" && (c.GetGrpcAccess() != nil || cfg.workloadBindings != nil || requiresWorkloadAuth(grpcItem)) {
		if _, err := workloadVerifier(grpcItem, cfg.workloadBindings); err != nil {
			return err
		}
	}
	if mtls := grpcItem.GetMtls(); mtls != nil {
		if err := ValidateMutualTLS(mtls); err != nil {
			return fmt.Errorf("server.grpc.mtls: %w", err)
		}
	}
	if !cfg.allowDataTrace && (c.GetData().GetDatabase().GetIsTrace() || c.GetData().GetRedis().GetIsTrace()) {
		return errors.New("必须关闭 SQL 和 Redis 命令追踪（isTrace）")
	}
	return nil
}

// ValidateMutualTLS 预检内网 gRPC 双向 TLS 服务端证书对与客户端根 CA 可读性。
func ValidateMutualTLS(files *config.MutualTls) error {
	_, err := loadGRPCMutualTLS(files)
	return err
}

func loadGRPCMutualTLS(files *config.MutualTls) (*tls.Config, error) {
	if files == nil {
		return nil, nil
	}
	certFile := strings.TrimSpace(files.GetCertFile())
	keyFile := strings.TrimSpace(files.GetKeyFile())
	caFile := strings.TrimSpace(files.GetClientCaFile())
	if certFile == "" || keyFile == "" || caFile == "" {
		return nil, errors.New("需要 certFile、keyFile 和 clientCaFile")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("无效的客户端 CA")
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientCAs:    roots,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}, nil
}
