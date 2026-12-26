// Package app kratos.go
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/go-kratos/kratos/v3"
	"github.com/go-kratos/kratos/v3/config"
	"github.com/go-kratos/kratos/v3/config/file"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/go-kratos/kratos/v3/transport/grpc"
	"github.com/go-kratos/kratos/v3/transport/http"
	conf "github.com/zhixingdx/public/api/config"
	log "github.com/zhixingdx/public/pkg/logger/kratoslog"
	"github.com/zhixingdx/public/pkg/secret/credentialref"
	"google.golang.org/protobuf/encoding/protojson"
)

func isNilServer(srv transport.Server) bool {
	if srv == nil {
		return true
	}
	rv := reflect.ValueOf(srv)
	return rv.Kind() == reflect.Ptr && rv.IsNil()
}

// CollectServers 过滤 nil 与 typed-nil 指针，将 gRPC、HTTP 及后台 Worker（原生实现 transport.Server）合并为 Kratos Server 列表。
func CollectServers(gs *grpc.Server, hss []*http.Server, extras ...transport.Server) []transport.Server {
	servers := make([]transport.Server, 0, len(hss)+1+len(extras))
	for _, s := range hss {
		if s != nil {
			servers = append(servers, s)
		}
	}
	if gs != nil {
		servers = append(servers, gs)
	}
	for _, extra := range extras {
		if !isNilServer(extra) {
			servers = append(servers, extra)
		}
	}
	return servers
}

// NewServerApp 使用 Kratos 原生 transport.Server 统一托管 HTTP、gRPC 与后台 Worker（如 Temporal Worker），零 panic 返回错误。
func NewServerApp(logger log.Logger, conf *conf.Config, servers ...transport.Server) (*kratos.App, error) {
	active := make([]transport.Server, 0, len(servers))
	for _, srv := range servers {
		if !isNilServer(srv) {
			active = append(active, srv)
		}
	}
	if len(active) == 0 {
		return nil, errors.New("请检查配置文件，至少保证启动一个服务监听器或后台 Worker")
	}
	srvConf := conf.GetServer()
	return kratos.New(
		kratos.ID(srvConf.GetId()),
		kratos.Name(srvConf.GetName()),
		kratos.Version(srvConf.GetVersion()),
		kratos.Metadata(map[string]string{}),
		kratos.Logger(log.AsSlog(logger)),
		kratos.Server(active...),
	), nil
}

// UpdateDefaultConfig 根据启动参数更新配置文件，确保未显式声明 server 节点时仍具备稳定的服务身份供出站调用与可观测信号复用。
func UpdateDefaultConfig(c *conf.Config, id string, name string, version string) *conf.Config {
	if c == nil {
		c = new(conf.Config)
	}
	if c.Server == nil {
		c.Server = new(conf.Server)
	}
	if c.Server.Id == "" {
		c.Server.Id = id
	}
	if c.Server.Name == "" {
		c.Server.Name = name
	}
	serverName := c.Server.Name
	if c.Server.Version == "" {
		c.Server.Version = version
	}
	// 将 server.env 作为可观测性信号环境标识的唯一来源
	serverEnv := c.Server.Env

	if c.Trace != nil {
		if c.Trace.Service == "" {
			c.Trace.Service = serverName
		}
		if c.Trace.Env == "" && serverEnv != "" {
			c.Trace.Env = serverEnv
		}
	}
	if c.Metrics != nil {
		if c.Metrics.Service == "" {
			c.Metrics.Service = serverName
		}
		if c.Metrics.Env == "" && serverEnv != "" {
			c.Metrics.Env = serverEnv
		}
	}

	return c
}

// LoadFileConf 加载文件配置
func LoadFileConf(flagconf string) (config.Config, *conf.Config) {
	c := config.New(config.WithSource(file.NewSource(flagconf)))
	if err := c.Load(); err != nil {
		panic(err)
	}
	var bc conf.Config
	if err := c.Scan(&bc); err != nil {
		_ = c.Close()
		panic(err)
	}
	// Kratos 默认忽略未知字段。严格读取监听器，以免证书配置拼错后启用明文。
	if listener := bc.GetServer().GetGrpc(); listener != nil {
		raw := c.Value("server.grpc").Load()
		data, err := json.Marshal(raw)
		if err == nil {
			err = protojson.Unmarshal(data, listener)
		}
		if err != nil {
			_ = c.Close()
			panic(fmt.Errorf("server.grpc: %w", err))
		}
		if fields, ok := raw.(map[string]any); ok {
			if _, configured := fields["mtls"]; configured && listener.Mtls == nil {
				_ = c.Close()
				panic("server.grpc.mtls 须为对象")
			}
		}
	}
	// 严格解析订阅配置。监听器接入和操作例外只能在服务代码中声明。
	if raw := c.Value("tenantValidity").Load(); raw != nil {
		validity := new(conf.TenantValidity)
		data, err := json.Marshal(raw)
		if err == nil {
			err = protojson.Unmarshal(data, validity)
		}
		if err != nil {
			_ = c.Close()
			panic(fmt.Errorf("tenantValidity: %w", err))
		}
		bc.TenantValidity = validity
	}
	if rawClientTLS := c.Value("grpcClientTLS").Load(); rawClientTLS != nil {
		clientTLS := new(conf.ClientTLS)
		data, err := json.Marshal(rawClientTLS)
		if err == nil {
			err = protojson.Unmarshal(data, clientTLS)
		}
		if err != nil || clientTLS.GetCertFile() == "" || clientTLS.GetKeyFile() == "" || clientTLS.GetCaFile() == "" {
			_ = c.Close()
			if err != nil {
				panic(fmt.Errorf("grpcClientTLS: %w", err))
			}
			panic("grpcClientTLS 须同时配置 certFile、keyFile 和 caFile")
		}
		bc.GrpcClientTLS = clientTLS
	}
	if err := credentialref.ExpandConfig(&bc); err != nil {
		_ = c.Close()
		panic(fmt.Errorf("解析部署凭据失败: %w", err))
	}
	return c, &bc
}
