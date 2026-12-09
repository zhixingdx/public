// Package ann Service 服务配置
package ann

import "entgo.io/ent/entc/gen"

// 当前服务的注解

// Service _

// Service 服务配置
type Service struct {
	// 服务名
	ServiceName string `yaml:"serviceName"`
	// 类别，在微服务中，分给不同的服务进行分类 如 base、app
	ServiceType string `yaml:"serviceType"`
	// proto 目录路径
	ProtoPath string `yaml:"protoPath"`
	// proto 的引用目录
	ProtoImportPath string `yaml:"protoImportPath"`
	// ProtoGoModule 指定本服务 PB 所属的 Go 模块或目录前缀。默认使用平台公共 API。
	ProtoGoModule string `yaml:"protoGoModule"`
	// 权限配置的路径
	PermissionsPath string `yaml:"permissionsPath"`
	// 权限配置的父级ID
	PermissionsParentID string `yaml:"permissionsParentID"`
	// RPC 类型
	RPCType string `yaml:"rpcType"`
	//  API 前缀
	APIPrefix string `yaml:"apiPrefix"`
	// DisablePortal 关闭 Portal 与 PortalPlus 契约及生成实现。
	DisablePortal bool `yaml:"disablePortal"`
	// DisableAutoPortal 仅关闭自动生成的 Portal 契约与实现（保留手写 PortalPlus）。
	DisableAutoPortal bool `yaml:"disableAutoPortal"`
	// ConfirmTemporaryS3Uploads 使写入 S3Presign 字段时确认临时直传对象。
	ConfirmTemporaryS3Uploads bool `yaml:"confirmTemporaryS3Uploads"`
	// DefaultMaxBatchSize 指定本服务表级批量请求默认最大元素数；0 表示沿用全仓硬上限，正数不能超过 BatchMaximumSize。
	DefaultMaxBatchSize int `yaml:"defaultMaxBatchSize"`
}

const serviceNameKey = "Service"

// Name _
func (Service) Name() string {
	return serviceNameKey
}

// GetService 获取服务配置
func GetService(graph *gen.Graph) *Service {
	ann := graph.Annotations[serviceNameKey]
	if ann == nil {
		return &Service{}
	}
	conf, _ := ann.(Service)
	return &conf
}
