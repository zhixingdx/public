package otlp

import (
	"os"

	"github.com/google/uuid"
	"github.com/zhixingdx/public/api/config/v1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// 同一 Pod 内容器重启会复用主机名和 Pod UID。进程身份独立于 Kratos 注册 ID。
var processID = uuid.NewString()

// InstanceID 供标准输出与 OTLP 使用同一个进程标识。
func InstanceID() string { return processID }

// NewResource 从服务登记和 Downward API 构建三路信号的公共身份。
// 主机和容器标识只接受运行环境通过 OTEL_RESOURCE_ATTRIBUTES 或采集端提供的真实值。
func NewResource(server *config.Server) *resource.Resource {
	attrs := []attribute.KeyValue{
		semconv.ServiceName(server.GetName()),
		semconv.ServiceNamespace("pivot"),
		semconv.ServiceInstanceID(processID),
	}
	add := func(key attribute.Key, value string) {
		if value != "" {
			attrs = append(attrs, key.String(value))
		}
	}
	add(semconv.ServiceVersionKey, server.GetVersion())
	add(semconv.DeploymentEnvironmentNameKey, server.GetEnv())
	add(semconv.K8SNamespaceNameKey, os.Getenv("PIVOT_K8S_NAMESPACE"))
	add(semconv.K8SPodNameKey, os.Getenv("PIVOT_K8S_POD_NAME"))
	add(semconv.K8SPodUIDKey, os.Getenv("PIVOT_K8S_POD_UID"))
	add(semconv.K8SNodeNameKey, os.Getenv("PIVOT_K8S_NODE_NAME"))
	return resource.NewSchemaless(attrs...)
}
