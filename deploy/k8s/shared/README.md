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

## HTTP 入口与镜像匹配

[服务清单](catalog.yaml)定义端口和依赖，[路由模板](templates/routes.yaml)根据启用状态、域名和 routes 开关生成规则。设置了 `employeeListener` 的服务在[路径清单](http-routes.yaml)中按端列出开放接口。其他服务按角色前缀转发。IAM 授权使用上游实际注册的 RPC 名称。升级前对照目标镜像、监听端口、路径和会话校验，确认管理和成员域名分离。

| 服务 | 路由与授权 |
| --- | --- |
| calendar | 当前 Chart 把员工 Manage 改写到 Portal 12109，请先核对锁定镜像的监听器。新版 shared-calendar 已使用 Manage 11109。切换到该版前须配套更新端口、上游前缀及路径清单，单换镜像会导致路由不匹配 |
| resource | 员工访问 Manage。成员资料读取通过受信业务网关和内网 gRPC |
| content | 按 Manage 与 Portal 前缀分别转发。员工和成员按本次核验的租户账号点赞收藏，评论沿用独立的账号认证 |
| facility | 员工台账走 Manage。设备配对、心跳、终端凭据和终端业务走内网同一监听器 |
| ai | 员工配置与个人业务走 Manage。成员 Portal 仅提供清单开放的广场、上架项对话和本人历史 |
| frontend | 员工编辑、发布和读取配置走 Manage。成员按域名、站点租户和当前身份读取发布内容，核对 `extra.domains` |
| assessment | 设置 `services.assessment.image` 和 `enabled`。`shared-assessment-runtime` 需含 `config.yaml`、`fields.json`。员工与成员分别暴露 91 和 16 条业务路径，10209 只在内网开放。核对[审批、元数据与 AI 许可](../../../backend/shared/assessment/README.md) |
| elearning | 员工与成员各走本端清单，运行时 Secret 提供各副本一致的 `extra.ticketKey`。另核对审批流程、媒体和行业回调 |
| studio | 员工与成员各走本端清单，核对审批流程所有者、私有文件、AI 和知识库依赖 |

AI 需使用支持双监听器的镜像和同环境的 shared-member。公共模型配置放在 shared-ai-runtime Secret 的 config.yaml 下的 `extra.publicModels`，不要写进 ConfigMap。员工卡片默认指向内网 Manage。成员卡片使用托管网关的 `portalHost`，未配置时指向内网 Portal。使用其他网关时分别设置 `services.ai.config.extra.publicBaseURL` 和 `memberBaseURL`。
