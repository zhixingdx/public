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

## 现有镜像的 HTTP 入口

`http-routes.yaml` 是日历、资源、内容、设施、前端配置、课程和 AI 七个服务的公网路径清单。每个路径相对于 `/api/shared/<服务>/<manage 或 portal>/`。Helm 的路由 Job 将同一服务、同一受众的路径合成一条固定 ID 的 APISIX 路由。员工通过 `gateway.manageHost` 访问，APISIX 将路径改写为镜像原生路径，保留员工会话交给租户 IAM 校验。成员域名由 `gateway.portalHost` 配置。

| 服务 | 员工 Manage 上游 | 成员入口及待处理事项 |
| --- | --- | --- |
| calendar | 日历的员工 Portal 监听器 | 当前个人日历也以员工身份为主体。成员日历需独立定义访问权限。 |
| resource | 27 个员工动作直达 Manage 11108 | 成员资料库有受信内网 gRPC 契约。对外提供成员读取需要接入 shared-member。 |
| content | 员工域名直达 Manage 11102，站点域名直达 Portal 12102 | 配置完成租户鉴权迁移的镜像后启用。员工 IAM 按当前租户及动作授权。成员可见性依赖 shared-member，互动账号仍依赖 base-user。 |
| facility | 43 个员工动作直达 Manage 11113 | 设备配对、心跳、终端凭据和终端运行业务通过内网 Service 的同一 Manage 监听器访问。 |
| ai | 员工配置和个人业务走 Manage 11105，保留原有员工公网清单。员工 A2A 与语音运行入口保留在内网。 | 成员域名转发到 Portal 12105，仅开放广场列表和详情、上架项卡片与 A2A、本人历史查询。 |
| frontend | 配套镜像的 Manage 11101 提供配置编辑、发布及员工读取 | Portal 12101 在站点域名上提供五个发布态读取接口，携带令牌时通过 shared-member 核验本站成员及当前身份。服务根据 HTTP Host 在 `extra.domains` 中查找站点所属租户；部署方为独占站点配置映射，共用域名留空时服务拒绝读取。 |

员工接口的镜像原生 RPC 名称用于 IAM 授权。新增公网路径应先核对镜像的实际鉴权，再更新清单。设备凭据、受信 gRPC 和平台管理监听器各自沿用服务端的身份机制。


AI 需使用支持双监听器的镜像和同环境的 shared-member。公共模型配置放在 shared-ai-runtime Secret 的 config.yaml 下的 `extra.publicModels`，不要写进 ConfigMap。员工卡片默认指向内网 Manage。成员卡片使用托管网关的 `portalHost`，未配置时指向内网 Portal。使用其他网关时分别设置 `services.ai.config.extra.publicBaseURL` 和 `memberBaseURL`。
