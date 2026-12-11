# Shared 服务部署

每个环境在独立命名空间安装一份 release，例如 dev-shared。租户员工从 manageHost 访问 Manage，成员从 portalHost 访问 Portal。员工 IAM、审计和其他 Base 依赖从同环境的 Base 命名空间解析。任务属于员工工作台，只提供 Manage 和内网 gRPC。成员服务同时提供 Manage 和 Portal。

在目标命名空间准备 shared-<服务>-runtime Secret，config.yaml 仅包含该服务专用的 MySQL DSN、服务密钥及所需的 Redis 凭据。部署账号仅获授本库权限。成员 Secret 还需要 fields.json 和 password.pem，按成员服务的密钥格式生成并在升级时复用。路由 Job 从 shared-route-admin Secret 的 admin 键读取网关凭据。运行容器只挂载本服务的 Secret。

```yaml
# dev-values.yaml。其他环境替换 Host、Redis 地址和对应的环境 Secret。
gateway:
  manageHost: dev.example.com
  portalHost: member.dev.example.com
redis:
  address: redis.example.internal:6379
services:
  member:
    enabled: true
```

```sh
helm upgrade --install shared deploy/k8s/shared -n dev-shared --create-namespace -f dev-values.yaml --wait
```

命名空间前缀用于推导环境和 Base 命名空间，支持通过 environment 和 baseNamespace 覆盖。dev、test、poc 默认分别使用 Redis DB 1、6、11，缓存前缀含命名空间和服务名。各环境独立配置域名。路由随安装、升级和回滚同步，单服务可通过 routes.manage 和 routes.portal 关闭对应路由。平台域名由平台应用管理。

审批服务使用员工 Manage 和内网来源服务 gRPC。评论通过内网 gRPC 提供给业务服务，两个 HTTP 健康监听仅供集群探测。审批和评论启用前，在 Temporal 建立与 release 命名空间同名的业务命名空间，历史保留 30 天。评论 Secret 的 config.yaml 还需提供 data.search.user 和 password，授权索引为 <命名空间>_shared-comment-comments。将 OpenSearch 的 CA 公共证书放入同一 Secret 的 search-ca.crt。
