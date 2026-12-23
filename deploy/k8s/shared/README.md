# Shared 服务部署

每个环境在独立命名空间安装一份 release，例如 dev-shared。租户员工从 manageHost 访问员工入口，成员从 portalHost 访问成员入口。员工 IAM、审计和其他 Base 依赖从同环境的 Base 命名空间解析。日历、任务、运营、项目和成员服务均提供独立的 Manage 和 Portal。任务来源同步仅走内网 gRPC。支付沿用[独立的双 IAM 入口](#支付部署)。

在目标命名空间准备 shared-<服务>-runtime Secret，config.yaml 仅包含该服务专用的 MySQL DSN、服务密钥及所需的 Redis 凭据。部署账号仅获授本库权限。成员 Secret 还需要 fields.json 和 password.pem，按成员服务的密钥格式生成并在升级时复用。路由 Job 从 shared-route-admin Secret 的 admin 键读取网关凭据。运行容器只挂载本服务的 Secret。

服务容器默认请求 `25m` CPU 和 `64Mi` 内存。通过 `resources.requests` 统一调整，或在 `services.<服务>.resources.requests` 按字段覆盖，未指定的字段沿用全局值。服务 Deployment 只渲染 `requests`，即使 values 中提供了 `limits` 也会忽略。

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

[租户有效期](../README.md#租户有效期)默认启用本地缓存，接入服务自动获得 `services.base-subscription`，地址随 `baseNamespace` 和 `clusterDomain` 变化。可用顶层 `subscriptionAddress` 覆盖。自定义命名空间时同步配置 [Base 的 sharedNamespace 和授权清单](../base/README.md#租户有效期)。仅部署部分服务且没有订阅服务时显式设置 `tenantValidity.disabled: true`。评论、履约无此依赖。支付仅在业务 Portal 校验，统一配置不放宽 `services.payment.config` 的限制。

JWT 模式将 `verifier.pem` 放入各调用服务已有的运行 Secret，Chart 自动配置 `tenantValidity.key: file:///run/service-secret/verifier.pem`。该字段可由运行 Secret 的 `config.yaml` 覆盖。签发私钥仅属于 Base 订阅服务。

审批提供员工 Manage、成员 Portal 和内网来源服务 gRPC。审批与工作流使用同一 Temporal 地址和命名空间，历史保留 30 天。按[审批 mTLS 示例](../examples/approval/README.md)配置工作流连接与网络策略。

评论通过内网 gRPC 提供给业务服务，两个 HTTP 健康监听仅供集群探测。启用前在 Temporal 建立与 release 命名空间同名的业务命名空间，历史保留 30 天。评论 Secret 的 config.yaml 还需提供 data.search.user 和 password，授权索引为 <命名空间>_shared-comment-comments。将 OpenSearch 的 CA 公共证书放入同一 Secret 的 search-ca.crt。

## HTTP 入口与镜像匹配

[服务清单](catalog.yaml)定义端口和依赖，[路由模板](templates/routes.yaml)根据启用状态、域名和 routes 开关生成规则。设置了 `employeeListener` 的服务在[路径清单](http-routes.yaml)中按端列出开放接口。其他服务按角色前缀转发。IAM 授权使用上游实际注册的 RPC 名称。升级前对照目标镜像、监听端口、路径和会话校验，确认管理和成员域名分离。

| 服务 | 路由与授权 |
| --- | --- |
| catalog | 员工 Manage 11116，成员 Portal 12116。10116 仅开放内网探针和经双向证书核验的交易服务核价 |
| trade | 员工 Manage 11117（49 条业务路径），成员 Portal 12117（13 条本人路径），内网探测 10117。Chart 默认开启 `data.noCreateSchema: true`，成员路由仅在显式配置 `services.trade.memberSite` 后开放，`shared-trade-runtime` 提供数据库、审计、经营清单与访问目录、支付与履约的双向 TLS 证书 |
| fulfillment | 只监听内网 gRPC 10118，限经双向证书核验的交易服务。无需网关、IAM 或成员站。普通人工交付无需订阅服务，官方店订阅交付需要订阅商业入口 |
| payment | 平台排障用 Manage 11111，租户员工用 Portal 12111。签名回调使用独立域名访问 12111。成员站无支付路由，10111 仅限内网 |
| task | 员工 Manage 11107，成员 Portal 12107 仅开放本人任务。来源投递及查询限已授权的 shared-operations、shared-project 使用内网 gRPC 10107。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引。见下方联动部署 |
| operations | 员工 Manage 11103（225 条业务路径），成员 Portal 12103（34 条业务路径），内网探测 10103。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引；按下方联动部署核对审批、AI、统计、对象存储与可选任务投递 |
| calendar | 须指定支持双入口的 services.calendar.image。员工个人日历与单位排程走 Manage 11109，成员本人日历走 Portal 12109，来源服务走内网 gRPC 10109。先开通[员工权限](../../../backend/shared/calendar/configs/examples/iam-rbac.yaml.example)，核对成员与单位服务地址。旧镜像的 Portal 曾承接员工请求，升级和回退均须成组切换镜像与路由 |
| resource | 员工访问 Manage。成员资料读取通过受信业务网关和内网 gRPC |
| content | 按 Manage 与 Portal 前缀分别转发。员工和成员按本次核验的租户账号点赞收藏，评论沿用独立的账号认证 |
| facility | 员工台账走 Manage。设备配对、心跳、终端凭据和终端业务走内网同一监听器 |
| ai | 员工配置与个人业务走 Manage。成员 Portal 仅提供清单开放的广场、上架项对话和本人历史 |
| frontend | 员工编辑、发布和读取配置走 Manage。成员按域名、站点租户和当前身份读取发布内容，核对 `extra.domains` |
| assessment | 设置 `services.assessment.image` 和 `enabled`。`shared-assessment-runtime` 需含 `config.yaml`、`fields.json`。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引。员工与成员分别暴露 91 和 16 条业务路径，10209 只在内网开放。核对[审批、元数据与 AI 许可](../../../backend/shared/assessment/README.md) |
| elearning | 员工与成员各走本端清单，运行时 Secret 提供各副本一致的 `extra.ticketKey`。另核对审批流程、媒体和行业回调 |
| project | 员工 Manage 11115，成员 Portal 12115，内网探测 10115。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引；使用独立 `shared-project-runtime` 和项目库，按下方示例核对入口和授权 |
| studio | 员工与成员各走本端清单，核对审批流程所有者、私有文件、AI 和知识库依赖 |

AI 需使用支持双监听器的镜像和同环境的 shared-member。公共模型配置放在 shared-ai-runtime Secret 的 config.yaml 下的 `extra.publicModels`，不要写进 ConfigMap。员工卡片默认指向内网 Manage。成员卡片使用托管网关的 `portalHost`，未配置时指向内网 Portal。使用其他网关时分别设置 `services.ai.config.extra.publicBaseURL` 和 `memberBaseURL`。

## 商品目录部署

启用 `services.catalog` 前指定目录镜像，使用受控账号在独立 MySQL 库建表并检查 `utf8mb4_0900_bin` 排序规则。运行账号仅授权本库 SELECT、INSERT、UPDATE，保留 `data.noCreateSchema: true`。在 `shared-catalog-runtime` 的 `config.yaml` 配置数据库、审计和[经营范围](../../docker/base/README.md#商品目录)。经营清单变更后更新全部副本。按[目录入站策略](../examples/catalog-ingress.yaml)限定网关和交易来源。将 [Base 入口示例](../examples/catalog-base-values.yaml) 中的 IAM、租户、审计授权追加到现有列表，避免 Helm 覆盖原授权。成员服务另放行本环境目录 Pod 到 10114 的会话核验。

托管网关只在指定 `services.catalog.memberSite: {tenantID: "10000", realm: default}` 后开放目录成员路径。将示例改为 `gateway.portalHost` 对应的唯一站点，网关覆盖客户端提交的租户和渠道。多个成员站需分域部署外部网关并逐站固定租户和渠道，关闭托管的目录成员路由。IAM 仅授予员工 HTTP 对应的操作。

启用内部核价时将目录服务证书、私钥、客户端 CA 放入本服务 Secret，在 `server.grpc.mtls` 下分别指定 `certFile`、`keyFile` 和 `clientCAFile` 到 `/run/service-secret/` 下的相应文件。未配置时只注册探针。核价只授权工作负载 `shared-trade`，禁止通过公网网关转发。

## 履约与交易联动

1. 为每个项目准备独立的履约库，使用 `utf8mb4_0900_bin` 和 UTC 时间。先用受控初始化账号建表，运行账号仅能访问履约库，保留 `data.noCreateSchema: true`。在 `shared-fulfillment-runtime` Secret 的 `config.yaml` 配置数据库、服务密钥和审计。向同一 Secret 放入服务证书 `service.crt`、私钥 `service.key` 和用于验证交易客户端的 `ca.crt`。服务证书 DNS 名需与交易端配置的 SNI 一致。
2. 按[履约入站示例](../examples/fulfillment-ingress.yaml)限制同命名空间的交易 Pod 访问 10118。将[审计入站示例](../examples/fulfillment-base-values.yaml)追加到 Base 的 `services.audit.extraIngress`，同步改为实际 Shared 命名空间。启用 `services.fulfillment.enabled` 并指定 `services.fulfillment.image`。Chart 使用 gRPC 端口的 TCP 探针。探针就绪后，仍须用交易服务的证书实际验证派单和查证。
3. 更新 `shared-trade-runtime`。在 `config.yaml` 内合并下列片段，保留已有的 `extra.commerceTLS` 和经营清单。证书、私钥和 CA 放在交易自己的 Secret 中，客户端证书的 SPIFFE 服务身份必须是 `shared-trade`。Chart 自动注入同环境的 `services.shared-fulfillment` 地址。交易员工与成员 HTTP 入口继续按项目核验租户有效期。

```yaml
extra:
  fulfillmentTLS:
    certFile: /run/service-secret/fulfillment-client.crt
    keyFile: /run/service-secret/fulfillment-client.key
    caFile: /run/service-secret/fulfillment-ca.crt
    serverNames: {shared-fulfillment: shared-fulfillment}
```

首次启用独立履约前，停止旧交易入口和后台 Worker，使用独立新库。先部署履约并验证工作负载身份，再成组切换交易服务、Worker 和前端。禁止新旧交易写入方混跑，不迁移历史数据。换证后重启对应工作负载。停用前先停止新接单并核对在途派单、交付与售后命令，保留两端业务库及回执。

## 官方店订阅购买

先准备[订阅商业入口](../base/README.md#官方店订阅商业入口)。在 `shared-catalog-runtime`、`shared-trade-runtime`、`shared-fulfillment-runtime` 分别放入客户端证书 `commerce.crt`、私钥 `commerce.key`、专用服务端 CA 公钥 `commerce-ca.crt`。每份客户端证书仅给所属工作负载使用，配置 clientAuth 和唯一 URI SAN `spiffe://oipivot.local/service/<服务名>`，例如 `spiffe://oipivot.local/service/shared-trade`。项目和环境之间不得共用签发根或客户端私钥。保留原有目录、支付、履约等交易专用双向 TLS 配置和商户经营清单。

```yaml
subscriptionPurchase:
  enabled: true
  # 默认使用本环境 Base 命名空间。其他拓扑覆盖此项，保留证书名 base-subscription。
  # address: base-subscription.dev-base.svc.cluster.local:13011
```

开关只给已启用的目录、交易和履约注入 `services.base-subscription-commerce` 与 `extra.subscriptionTLS`，不修改期限核验的 `subscriptionAddress`。目录同时要求交易入口开启 mTLS，默认读取本服务 Secret 中的 `service.crt`、`service.key`、`ca.crt`，保留原有专用证书路径时须在运行配置覆盖。支付仍无订阅商业权限。若配置出站网络策略，应允许三个客户端连接对应 Base 命名空间的订阅端口 13011。按实际证书查证选品、预览和交付权限，确认各调用方不能越权执行其他操作。

## 支付部署

默认关闭。启用前锁定 `services.payment.image`，预先迁移独立支付库，配置 `redis.address`，在 `temporal.address` 对应的集群创建与 release 命名空间同名的业务命名空间。保留既有环境的业务队列和工作流命名空间。Chart 默认 `data.noCreateSchema: true`。同一环境部署平台、业务两套 IAM 及 base-audit、base-tenant。

在 `shared-payment-runtime` Secret 的 `config.yaml` 中按[支付示例](../../../backend/shared/payment/configs/examples/zz-deployment.yaml.example)提供 32 字节 `data.secret`、MySQL DSN、Redis 密码、审计配置及必要的证书路径和授权。文件引用改用只读挂载目录 `/run/service-secret/`。Secret 最后加载，勿覆盖 Chart 的认证、回调和存储地址。

支付的整个 gRPC 监听（含历史业务 RPC）强制双向 TLS。Secret 同时提供 `service.crt`、`service.key` 和用于验证客户端证书的 `ca.crt`，调用方使用匹配 SPIFFE 服务名的证书。Chart 固定设置 `OIPIVOT_REQUIRE_GRPC_MTLS=true`，合并配置后若证书缺失、不可读或失效配置导致监听无法校验客户端，进程拒绝启动。`services.payment.config` 仅接受 `data.noCreateSchema` 布尔值。保留原密钥，更新 Secret 后滚动重启。

| 托管 HTTPS 入口 | 权限和路径 |
| --- | --- |
| `gateway.manageHost` | 原租户员工 `/api/shared/payment/portal/` 清单内 POST，经业务 base-iam 核验会话和租户。可用 `services.payment.routes.portal=false` 撤下 |
| `services.payment.platformHost` | 仅 `POST /api/shared/payment/manage/order/inspect`。固定平台租户 1000，经 platform-base-iam 和 `extra.supportTenants` 授权。可用 `routes.manage=false` 撤下 |
| `services.payment.callbackHost` | 仅 `POST /api/shared/payment/callback/<channelID>/<configVersion>`。Chart 据此生成 HTTPS `extra.callbackBaseURL`。保留原始正文与厂商签名头，剥离身份和令牌，由支付服务限制 1 MiB 并验签。可用 `routes.callback=false` 撤下 |

以上域名和 `gateway.portalHost` 使用互不相同的具体小写域名。未指定的入口不开放。网关需在 APISIX 终止 TLS 并启用与 Base 站点相同的 `serverless-pre-function` 插件。外部管理网关时自行提供对应回调地址和同等限制。网络策略只允许受控网关连接两个 HTTP 端口，10111 仅放行已授权的内网工作负载。成员本人及员工代表机构付款均从交易服务进入。

按[交易托管支付](../../../backend/shared/payment/README.md#交易托管支付)配置卖方及动作授权和店铺路由，默认没有交易授权。停收新单时仅关闭相应店铺的交易路由，在途资金结清前保留原授权、历史版本密钥、回调入口和 Temporal 巡检。

## 日历部署

[独立日历示例](../examples/calendar-shared-values.yaml)启用日历和成员服务。替换示例域名、Redis 地址和镜像，准备独立的 `shared-calendar-runtime` 和 `shared-member-runtime`。日历数据库连接使用 UTC 和 `parseTime=true`，保留原日历密钥。员工日历和单位排程按[员工日历授权说明](../../../frontend/project/tenant-web/README.md#我的日历与单位排程)配置。

日历服务通过 10114 调用成员服务的 `ValidateActiveMembers`，仅需把 `shared-calendar` 追加到 `services.member.config.extra.allowedMemberValidationCallers`。Helm 叠加配置时会覆盖整个数组，已有任务、运营和项目的环境应先合并为 `[shared-task, shared-operations, shared-project, shared-calendar]`，同时保留本站其他授权。成员枚举和明文读取保持原授权范围。启用默认拒绝网络策略的集群还需允许日历访问[服务清单](catalog.yaml)中登记的内网依赖。

## 项目协作部署

在下方任务示例之后叠加 [Base 项目授权](../examples/project-base-values.yaml)、[Shared 项目配置](../examples/project-shared-values.yaml) 和 [项目入站策略](../examples/project-ingress.yaml)。示例按 `dev-base` 与 `dev-shared` 分离。合并列表时保留其他已授权工作负载。项目入口只放行网关，任务 10107 另允许项目 Pod。已有默认拒绝策略的集群还须按[服务清单](catalog.yaml)放行项目到成员、审批、评论和 AI 的内部端口。

先升级支持项目来源的任务镜像。成员仅允许名单核验，IM 只允许同单位员工通知。办理租户在审批中心引用、发布并启用 `shared-project:releasePublish` 对应的流程与表单版本，安排独立员工审核。AI 需要服务绑定、租户开关和智能体授权。未启用的可选依赖在 `services.project.config.services` 下将对应地址设为空字符串。员工和成员分别核对管理动作与本人权限。终止联动前先回读、核销或撤销在途职责并保留原业务库。

## 任务、成员和运营联动部署

[Shared 示例](../examples/task-shared-values.yaml) 和 [Base 配套示例](../examples/task-base-values.yaml) 分别用于 `dev-shared` 与 `dev-base`。示例均不含密钥。更新镜像、域名、租户和命名空间，准备独立空库与运行 Secret。Helm 对列表整体替换，合并前保留当前环境已批准的调用方和入站规则。成员、运营和任务需使用配套新镜像。不要把已有成员镜像摘要当成支持名单核验的新版本。

1. 先部署 Base 依赖。示例只放通指定 Shared 工作负载到对应的 Base gRPC 端口。用 `extra.runtimeCallers` 允许任务调用工作流，用 `extra.notifyCallers` 允许任务发送本租户员工提醒。无需授予跨租户通知。网关和业务 Pod 的凭证分开。OpenIM 地址与环境在 Base IM 配置中，供应商密钥仅写入 `base-im-runtime` 的 `config.yaml` 下的 `extra.openim.secret`。
2. 部署成员服务。运行 Secret 提供数据库、Redis、`data.secret`、`fields.json` 和 `password.pem`。验证码凭证 `extra.authCodeToken` 与 base-safe 对应调用方一致。只允许运营枚举成员编号，名单核验另授予运营和任务。不开放明文读取。详见[成员服务配置](../../../backend/shared/member/configs/examples/zz-deployment.yaml.example)。
3. 部署任务服务。按租户设置 `memberTenants` 开放本人使用，按需增加 `memberDispatchTenants` 开放派发，`suspendedTenants` 可紧急暂停访问。任何租户具备 `SetTemplateVisibility` 权限的员工均可将本单位已发布模板共享给同渠道指定单位（`cross`）或全部单位（`public`）。未配置 `extra.flows` 时普通任务和员工提醒仍可用。启用自动段前，在[巡检联调说明](../../../backend/shared/task/test/inspection/README.md)中核对已发布的流程、节点版本及摘要，按消费租户和渠道填写配置。将 `services.task.config.workflow.namespace` 和 `temporal.address` 对齐 base-workflow 的实际命名空间与地址。Shared 其他服务可继续使用各自命名空间。
4. 最后为运营设置 `services.operations.config.services.shared-task`。未设置时运营只在本地保留待投递记录。接入前核对运营自身的审批、AI、统计和对象存储依赖，见[运营服务配置](../../../backend/shared/operations/README.md)。任务服务与运营服务分别使用 `shared-task-runtime` 与 `shared-operations-runtime`，不得复用成员凭证。

三个服务的运行 Secret 都通过只读挂载提供 `config.yaml`。如使用工作负载双向 TLS，服务端配置 `server.grpc.mtls`，出站配置 `grpcClientTLS`，分别指向本服务 `/run/service-secret/` 下的证书、私钥和 CA 文件。按所有上游的服务名配置 SNI，证书身份须与调用服务一致。使用受信内网明文连接时，参照[任务入站策略](../examples/task-ingress.yaml)隔离来源，限制 10107 仅允许已授权的运营和项目 Pod，员工与成员 HTTP 端口只面向网关命名空间。该独立清单需按集群实际标签和命名空间调整，再单独安装。更新 Secret 后滚动重启相关服务。

升级任务服务前，删除 Helm 有效值中的 `services.task.config.extra.officialTenantID`，同时检查 `shared-task-runtime` 的 `config.yaml`，移除其中的 `extra.officialTenantID`。复用历史 Helm 值时也要检查渲染结果，新镜像会拒绝含旧键的任务配置。保留其他服务的同名配置。

在仓库根执行以下命令做本地渲染验证。示例镜像与主机名只用于渲染。

```sh
helm lint deploy/k8s/base --namespace dev-base -f deploy/k8s/examples/base-values.yaml -f deploy/k8s/examples/task-base-values.yaml
helm lint deploy/k8s/shared --namespace dev-shared -f deploy/k8s/examples/task-shared-values.yaml
helm lint deploy/k8s/shared --namespace dev-shared -f deploy/k8s/examples/calendar-shared-values.yaml
python3 -m unittest discover -s deploy/k8s/shared/tests
```
