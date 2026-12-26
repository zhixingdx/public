# Shared 服务部署

每个环境在独立命名空间安装一份 release，例如 dev-shared。租户员工从 manageHost 访问员工入口，成员从 portalHost 访问成员入口。员工 IAM、审计和其他 Base 依赖从同环境的 Base 命名空间解析。日历、任务、运营、项目和成员服务均提供独立的 Manage 和 Portal。任务来源同步仅走内网 gRPC。支付沿用[独立的双 IAM 入口](#支付部署)。

启用删除归档的服务需要 [Temporal 审计确认补投](../README.md#审计确认补投)。连接默认使用 `temporal.address` 和 Release.Namespace，已有服务 `config.workflow.hostPort` 和 `config.workflow.namespace` 时分别优先使用。部署前先创建对应的 Temporal namespace。

在目标命名空间准备 shared-<服务>-runtime Secret，config.yaml 仅包含该服务专用的 MySQL DSN、服务密钥及所需的 Redis 凭据。部署账号仅获授本库权限。成员 Secret 还需要 fields.json 和 password.pem，按成员服务的密钥格式生成并在升级时复用。路由 Job 从 shared-route-admin Secret 的 admin 键读取网关凭据。运行容器只挂载本服务的 Secret。

服务容器默认请求 `25m` CPU、`64Mi` 内存和 `64Mi` 临时存储，临时存储上限 `1Gi`。通过 `resources.requests` 和 `resources.limits.ephemeral-storage` 调整，`services.<服务>.resources` 按字段覆盖。CPU 和内存仍只渲染请求。升级时合入新版默认值，核对原环境中此前被忽略的 `limits.ephemeral-storage`。

目录导出会在 `shared-resource` 本地创建 ZIP。该服务默认请求 `256Mi` 临时存储，上限 `5Gi`。磁盘型 `emptyDir` 挂载至 `/tmp`，由 `services.resource.tmpSizeLimit` 控制，默认 `4Gi`。单次导出的源文件总量最多 500 MiB。按实际并发调整临时卷和容器预算，为日志及可写层预留余量。超限时 kubelet 可能驱逐 Pod。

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

## 评测执行端

[Base 评测服务](../base/README.md#评测资产与交证) 就绪后，设置 `services.ai.enabled=true` 和 `eval.enabled=true`。只有 `shared-ai` 获得 `base-eval.<Base 命名空间>.svc.<集群域名>:10022` 地址。预先创建 Shared 的 Temporal 命名空间，默认使用 release 命名空间。若自定义 `services.ai.config.workflow`，核对地址、命名空间和队列独立性。

在 `shared-ai-runtime` 挂载专用客户端证书 `eval.crt`、`eval.key` 和服务端信任根 `eval-ca.crt`。客户端身份为 `shared-ai`，服务端校验名为 `base-eval`。不得复制服务端私钥。按[评测批次](../../../backend/shared/ai/docs/evaluation.md)配置合成专库与 `services.ai.config.extra.evalTargets`。仅检索可独立启用，送模另开 `model.enabled` 并核对接收范围与预算。停用时先撤回目标，保留交证与工作流配置直至在途原单核对完毕。

[真实 Agent 调试与评测](../../../backend/shared/ai/docs/agent-trials.md)分别授权。无工具目标不需要知识库。调试另配 `services.ai.config.extra.agentTrials`，只在受控配置中登记合成题。模型、知识与执行服务需分别核准同一用途。评测端不反向访问执行服务。

员工统一网关与独立站把 `run/agent/start` 和 `run/grounded/start` 分到仅 POST 的同步启动规则。两处都关闭重试并等待上游最多 120 秒。额外的负载均衡或反向代理也应留足时间。预览和查单沿用原规则。关闭员工入口时同步撤销启动规则。

## 模型客户端

默认关闭。在 [Base 模型服务](../base/README.md#模型供给与点数) 就绪后启用 `model.enabled`。只有 `shared-ai` 获得 `base-model.<Base 命名空间>.svc.<集群域名>:10021` 地址和双向 TLS 配置。在其运行 Secret 提供专属客户端 `model.crt`、`model.key` 和 `model-ca.crt`。服务端校验名为 `base-model`。项目和渠道须与供给方对应。员工使用 Manage，成员使用 Portal，个人对话由本次核验的租户账号持有。

在 `shared-ai-runtime` 提供独立的 `run-fields.json`，以 `extra.runFieldKeyFile` 只读加载。按 [privatefield](../../../backend/pkg/privatefield/protector.go) 格式设置 `active`、`encryption` 和 `index`。加密密钥和索引密钥分别用 32 个独立随机字节做 Base64 编码。各 AI 副本使用同一份材料，随运行库受控备份，不写入 values、ConfigMap 或日志。计费调用需要在 `services.ai.config.extra.runBudget.maxMicros` 显式设置整轮微点上限。缺省为 0，仅允许平台试用、自配和零价调用。

## HTTP 入口与镜像匹配

[服务清单](catalog.yaml)定义端口和依赖，[路由模板](templates/routes.yaml)根据启用状态、域名和 routes 开关生成规则。设置了 `employeeListener` 的服务在[路径清单](http-routes.yaml)中按端列出开放接口。其他服务按角色前缀转发。IAM 授权使用上游实际注册的 RPC 名称。升级前对照目标镜像、监听端口、路径和会话校验，确认管理和成员域名分离。

| 服务 | 路由与授权 |
| --- | --- |
| catalog | 员工 Manage 11116，成员 Portal 12116。10116 仅开放内网探针及经双向证书核验的购物车选品、交易核价、店铺授权、配货范围和支付财务核验 |
| promotion | 员工 Manage 11121，成员 Portal 12121。参见[营销部署](#营销部署) |
| cart | 员工 Manage 11120，成员 Portal 12120。两端各 2 条本人路径，启用前完成[账号来源和证书配置](#购物车部署) |
| aftersale | 员工 Manage 11122（22 条）、成员 Portal 12122（12 条）。配置 `services.aftersale.memberSite` 时须与同 release 的交易一致。运行时 Secret 提供 `trade-client.crt`、`trade-client.key`、`trade-ca.crt`，交易端须信任售后身份。独立安装需显式配置交易地址并放行对应来源 |
| finance | 员工 Manage 11124，仅 35 条 POST。无 Portal 或成员站绑定。[租户财务部署](#租户财务部署) |
| invoice | 员工 Manage 11123（采购和销售共 42 条）、成员 Portal 12123（14 条）。`services.invoice.memberSite` 绑定时须与同 release 的交易一致。运行时 Secret 独立提供 `trade-client.crt`、`trade-client.key`、`trade-ca.crt` 与 `catalog-client.crt`、`catalog-client.key`、`catalog-ca.crt`。交易与目录须信任发票服务身份。私有存储放行发票服务，浏览器上传还需在存储侧配置对应宿主的 CORS。独立部署时显式配置两端服务地址和对应网络策略。 |
| trade | 员工 Manage 11117 和成员 Portal 12117，路径按 [Manage](../../../backend/api/shared/trade/v1/plus_service.proto) 和 [Portal](../../../backend/api/shared/trade/v1/plus_portal_service.proto) 契约逐条核对。启用售后后 10117 须配置双向认证。Chart 默认开启 `data.noCreateSchema: true`，成员路由仅在显式配置 `services.trade.memberSite` 后开放，`shared-trade-runtime` 提供数据库、审计配置及访问目录、支付与履约的双向 TLS 证书 |
| inventory | 员工 Manage 11119 仅开放 35 个 POST 路径，含退回质检、盘点和调账复核。库存预留、发运和退回登记使用内网 gRPC 10119。依赖 IAM、租户、审计、有效期核验、私有存储和目录。库存经双向 TLS 核实配货、门店查看范围和规格耗量 |
| fulfillment | 员工 Manage 11118，内网 gRPC 10118 默认仅放行交易，独立授权后财务可只读取数。工作台核验目录经营权，官方店订阅交付另需订阅商业入口 |
| payment | 平台排障及商户核准用 Manage 11111，租户员工用 Portal 12111。签名通知、支付宝授权回跳使用独立域名访问 12111。成员站无支付路由，10111 仅限内网 |
| task | 员工 Manage 11107，成员 Portal 12107 仅开放本人任务。来源投递及查询限已授权的 shared-operations、shared-project 使用内网 gRPC 10107。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引。见下方联动部署 |
| operations | 员工 Manage 11103（228 条业务路径），成员 Portal 12103（35 条业务路径），内网探测 10103。活动评审绑定的查询和预检仅开放员工 Manage。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引；按下方联动部署核对审批、AI、统计、对象存储与可选任务投递 |
| calendar | 须指定支持双入口的 services.calendar.image。员工个人日历与单位排程走 Manage 11109，成员本人日历走 Portal 12109，来源服务走内网 gRPC 10109。先开通[员工权限](../../../backend/shared/calendar/configs/examples/iam-rbac.yaml.example)，核对成员与单位服务地址。旧镜像的 Portal 曾承接员工请求，升级和回退均须成组切换镜像与路由 |
| resource | 员工访问 Manage。成员资料读取通过受信业务网关和内网 gRPC |
| content | 按 Manage 与 Portal 前缀分别转发。员工和成员按本次核验的租户账号点赞收藏，评论沿用独立的账号认证 |
| facility | 员工台账走 Manage。设备配对、心跳、终端凭据和终端业务走内网同一监听器 |
| ai | 员工配置与个人业务走 Manage。成员 Portal 仅提供清单开放的广场、上架项对话和本人历史 |
| frontend | 员工编辑、发布和读取配置走 Manage。成员按域名、站点租户和当前身份读取发布内容，核对 `extra.domains` |
| assessment | 设置 `services.assessment.image` 和 `enabled`。`shared-assessment-runtime` 需含 `config.yaml`、`fields.json`。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引。员工与成员分别暴露 91 和 16 条业务路径，10209 只在内网开放。核对[审批、元数据与 AI 许可](../../../backend/shared/assessment/README.md) |
| elearning | 员工与成员各走本端清单，运行时 Secret 提供各副本一致的 `extra.ticketKey`。另核对审批流程、媒体和行业回调 |
| project | 员工 Manage 11115，成员 Portal 12115，10115 用于内网探测和 AI 原单核验。Chart 默认开启 `data.noCreateSchema: true`，上线前先用受控初始化账号建表并核对索引；使用独立 `shared-project-runtime` 和项目库，按下方示例核对入口和授权 |
| studio | 员工与成员各走本端清单，核对审批流程所有者、私有文件、AI 和知识库依赖 |

AI 需使用支持双监听器的镜像和同环境的 shared-member。启用[模型客户端](#模型客户端)后，由 [base-model](../../../backend/base/model/README.md#配置与开放顺序) 管理生成模型的连接、凭据、部署、费率和用途路由。先核对消费单位的可用范围与点数，再在 Agent 版本中设置 `allowedSources`。留空 `deploymentVersionID` 时按用途路由，指定版本时仍须满足消费单位的授权和来源限制。

开放工作室问答时，在 `shared-ai` 的 `extra.boundCallers` 和 `base-knowledge` 的 `extra.runtimeCallers` 中分别授权 `shared-studio`。在 `shared-ai` 的 `extra.studioDeploymentVersions` 列出获批的平台部署版本 ID。工作室绑定的 Agent 需指定名单内的 `deploymentVersionID`，仅允许 `PLATFORM` 来源，并已发布、启用。按[受限调用规则](../../../backend/shared/ai/internal/biz/bound.go)核验 `shared-studio / askStudio` 的授权资料和消费单位。

员工卡片默认指向内网 Manage。成员卡片使用托管网关的 `portalHost`，未配置时指向内网 Portal。使用其他网关时分别设置 `services.ai.config.extra.publicBaseURL` 和 `memberBaseURL`。

## AI 入站

启用 AI 后，`shared-ai-ingress` 只允许以下入站。检查 CNI 支持 NetworkPolicy，并核对叠加规则，避免其他策略扩大准入。节点上的 TCP 探针和 AI 主动向 OTLP 推送指标无需额外 Pod 来源。

| TCP 端口 | 允许的来源 |
| --- | --- |
| 11105、12105 | `gateway.namespace` 中符合 `gateway.podLabels` 的网关 Pod。默认命名空间为 `gateway`，标签为 `app.kubernetes.io/name=apisix` 和 `app.kubernetes.io/instance=gateway`。使用外部网关时即使 `gateway.managed: false` 也要填实际值。 |
| 10105 | 本次 Shared 命名空间内，`app.kubernetes.io/name` 为 `shared-facility`、`shared-studio`、`shared-operations` 或 `shared-assessment` 的 Pod。跨命名空间调用需独立配置限定来源的策略。 |
| 15105 | 仅在联用项目和 AI 时开放。同一命名空间、同一次发布的 `shared-project` 通过双向认证调用，普通 10105 不接受项目身份。 |

网络准入后，分别按实际授权核对 `extra.tokenIssuers`、`extra.boundCallers` 和 `extra.executionCallers`。默认受信内网模式依赖调用方申明身份，应限制创建工作负载、修改标签及策略的权限。各调用方需要独立验证身份时，在 AI 及其所有客户端同时配置双向 TLS，核对证书 URI 与服务名。AI 到知识服务的 `extra.knowledgeTLS` 只用于该下游，不能用于验证 AI 的入站调用方。另需核对[知识服务入站](../base/README.md#知识服务入站)。

## 独立成员站

在 [Base](../base/README.md#独立站点与成员服务入站) 启用 `memberSite.enabled`，核对 `sharedNamespace` 和已授权的服务。Shared 使用现有 `services.frontend.config.extra.siteDomainSuffix`，填入小写 DNS 后缀，省略协议、端口和租户标签。以下片段叠加到已配置本环境镜像、数据库、Redis 和 Secret 的 values。

```yaml
services:
  frontend:
    enabled: true
    config:
      extra:
        siteDomainSuffix: dev.example.com
  member:
    enabled: true
```

Chart 向 `shared-frontend` 注入 `base-tenant.<baseNamespace>.svc.<clusterDomain>:10017`，通过当前 Shared 命名空间的 `shared-member:10114` 核验成员会话。独立部署时可在 `services.frontend.config.services` 覆盖这两个地址。保留原有 `extra.domains`、读取权限和服务地址。运行 Secret 后加载，检查其中是否存在冲突的后缀或连接配置。成员密钥、数据库凭据、`extra.authCodeToken`、mTLS 私钥均通过各服务的 Secret 配置，证书使用挂载文件。双向认证需与对应服务端同时配置。

独立站由 [Web Chart](../web/README.md) 逐站绑定精确域名、渠道和租户，保留原始 Host，不需要改动统一入口的 `gateway.portalHost`。首次访问默认域名时，`shared-frontend` 调用 `ResolveMyTenantRealm`，确认租户和渠道有效后会[初始化并发布站点](../../../backend/shared/frontend/README.md#成员站点与域名)。自有域名须另行核实与绑定。启用后缀后，已有域名绑定同样会校验渠道，升级前核对现有入口传入的渠道。

**按业务准备上游**　成员入口涉及下列服务。所有启用项均需独立数据库和运行凭据、员工 Manage 鉴权所用的业务 IAM、审计和 10011 有效期校验。核对 Base 侧的 `allowedIssuers`、实际部署的 [gRPC 依赖](catalog.yaml) 与网络规则。默认拒绝网络的集群还需允许网关访问各自的 Portal 端口，允许调用方到成员 10114。选配业务须单独启用并合并所需 `extraIngress`、成员核验授权和业务配置，Web 不会自动开通它们。

| 服务 | 额外安装条件 |
| --- | --- |
| 员工和成员文件 | 启用对应的业务服务与 Base Static，使用 `storagePrefixes` 追加受信存储前缀。跨命名空间访问 `base-static:10004` 的名单见 [Base 清单](../base/catalog.yaml)。确保 `sharedNamespace` 和实际 Shared 命名空间一致。 |
| frontend、member | Base 的成员站规则覆盖基本依赖。前端服务签发私有媒体时另配 base-static 和文件前缀，通行证绑定另配 base-user。员工站与成员站分别核对身份来源 |
| catalog、trade | [交易入站策略](#交易入站策略)、目录和交易完整链路。成员访问限本站商品及本人订单，不接入订阅购买与支付财务接口 |
| promotion | 仅开放本站可领列表、领券与本人券包 3 条 POST |
| cart | 按[购物车部署](#购物车部署)启用，仅开放本站成员本人购物车的读取和修改 |
| calendar、task、approval | 需要租户目录。任务和审批另需 IM 和工作流，审批还需静态服务。按业务配置来源及成员校验授权 |
| operations、project、assessment、studio | 需要租户目录、静态服务、审批与 AI。运营和工作室另需统计，工作室还需知识库，项目还需任务、IM 和评论 |
| content、elearning | 需要统计和评论。内容另需用户服务，课程另需租户目录、审批、媒体配置和独立票据密钥 |

用独立测试租户验证首访、成员登录、切换身份、匿名与已登录的内容可见范围，并复测统一入口。错域名、错渠道、跨站令牌和员工管理路径应被拒绝。到期时单独核对员工续订入口与成员站受限提示。

## 商品目录部署

启用 `services.catalog` 前指定目录镜像，使用受控账号在独立 MySQL 库建表并检查 `utf8mb4_0900_bin` 排序规则。运行账号仅授权本库 SELECT、INSERT、UPDATE，保留 `data.noCreateSchema: true`。在 `shared-catalog-runtime` 的 `config.yaml` 配置数据库和审计。目录、交易和前端使用同版契约，首次按空库初始化。

按 [IAM 操作清单](../base/examples/README.md)和[店铺授权](../../../backend/shared/catalog/README.md#开店授权和营业)分配权限。新店默认停用。创建人取得本店启停、选品、价格、上架、陈列和网点关联权限。另行授予销方绑定权限，核准主体并完成生效绑定后才能启用。先选整款发布版，再配置规格价格和受众。实物自提需先关联营业网点。

目录经 `base-static:10004` 签发私有图片上传凭证、确认临时对象和生成短期预览。Chart 注入 `data.objectStore` 和服务地址，目录无需桶密钥。Base 的 `static.storageClients` 按工作负载放行，与交易开关独立。若有额外出站策略或外置存储服务，确认目录能连接该端口。

未使用[交易入站策略](#交易入站策略)时，按[目录入站示例](../examples/catalog-ingress.yaml)限定网关、交易和支付来源。未开启 Base 交易入站时，按 [Base 入口示例](../examples/catalog-base-values.yaml) 将 IAM、租户、审计授权追加到现有列表，避免 Helm 覆盖原授权。成员服务另放行本环境目录 Pod 到 10114 的会话核验。

Shared 统一网关只在指定 `services.catalog.memberSite: {tenantID: "10000", realm: default}` 后开放目录成员路径。将示例改为 `gateway.portalHost` 对应的唯一站点，网关覆盖客户端提交的租户和渠道。独立成员站在各自 Web release 固定租户和渠道，避免与统一域名重复绑定。IAM 按员工操作授权。图片上传 `UploadCredential` 复用普通或订阅草稿权限，不另授予。

启用内部核价时将目录服务证书、私钥、客户端 CA 放入本服务 Secret。托管交易或同一 release 开启库存、履约、购物车之一时 Chart 在 `server.grpc.mtls` 下默认引用 `/run/service-secret/` 下的 `service.crt`、`service.key`、`ca.crt`，强制开启 mTLS。单独部署目录时可自行指定 `certFile`、`keyFile` 和 `clientCAFile`，未配置时只注册探针。`shared-trade` 专用核价和交易授权查询、收款销方查询和店铺财务权限核验。内网方法禁止通过公网网关转发。

## 营销部署

`services.promotion.enabled` 与 `services.promotion.config.extra.enableSales` 默认关闭。当前实际交易尚未接入，只有隔离环境可开启发券测试。关闭后者不会解除门店在目录中的登记。

1. 启用 [Base 入站](../base/README.md#交易服务入站)，登记账号实际来源、强验证审计入口和 `shared-promotion` 专属只读账号状态身份。设置 `services.promotion.config.services.base-audit-accounts`。启用同实例目录，或另配 `shared-catalog` 地址及网络策略。目录核对 `spiffe://<信任域>/service/shared-promotion`。
2. 准备同版独立空库，在 `shared-promotion-runtime` 的 `config.yaml` 注入数据库、独立 `data.secret`、Redis 和审计凭据。Secret 根目录放置 `catalog-client.crt`、`catalog-client.key`、`catalog-ca.crt` 和 `account-client.crt`、`account-client.key`、`account-ca.crt`，分别核验 `shared-catalog` 与 `base-audit`。内网 10121 另备 DNS 为 `shared-promotion` 的 `service.crt`、`service.key` 与交易客户端签发根 `ca.crt`，仅向本实例的 `shared-trade` 开放。
3. 配置镜像、[Temporal 到期任务](../../../backend/shared/promotion/README.md)和租户有效期校验，确认成员会话及管理授权。成员入口需配置 `services.promotion.memberSite` 并在对应站点开启 `extensions.promotionEnabled`。应急暂停新发券用 `extra.disabledWrites`，保留到期任务、查证和原订单收尾，禁止通过停用后端跳过营销核价。

## 购物车部署

`services.cart.enabled` 默认关闭。目录直购和订阅采购可单独运行。

1. 按[账号删除和恢复确认](../../../backend/base/audit/README.md#账号删除和恢复确认)准备同一项目的强验证审计入口。在 `extra.producer.identities` 登记实际租户的 IAM、成员归档来源与部署名，给购物车专用证书授予 `readAccountState: true` 和 `readPayload: false`。项目独立用库，禁止并行未认证写入。逐租户核实来源完整后，才可将该入口的内网地址及端口填入 `services.cart.config.services.base-audit-accounts`。常规审计地址 `base-audit` 另配。
2. 准备同版空库和 `shared-cart-runtime`。在 Secret 的 `config.yaml` 配置独立 MySQL 连接、至少 32 字节的独立 `data.secret`、Redis 凭据和审计生产者配置。Chart 从 `redis.address` 和 `redis.db` 装配限流连接。目录客户端使用 `catalog-client.crt`、`catalog-client.key`、`catalog-ca.crt`，目录核验 URI SAN `spiffe://<信任域>/service/shared-cart`。账号客户端另发 `account-client.crt`、`account-client.key`、`account-ca.crt`。两组文件放在该 Secret 根目录，分别核验服务端 `shared-catalog` 和 `base-audit`。
3. 在同一 Secret 根目录单独提供服务端证书 `service.crt`（DNS `shared-cart`）、私钥 `service.key` 和交易调用方签发根 `ca.crt`。Chart 将三者挂载到 `/run/service-secret/`，生成 `server.grpc.mtls` 并强制双向认证。不要复用目录和账号查询的凭据。10120 仅接受同命名空间、同 release 的 `shared-trade`，业务方法还要核验客户端 URI SAN `spiffe://<信任域>/service/shared-trade`。确认集群网络插件执行 NetworkPolicy。容器探针只检查 TCP。
4. 开通 [Base 入站](../base/README.md#交易服务入站)、订阅校期和共享成员会话查询。启用同一 release 的目录，或配置 `services.cart.config.services.shared-catalog`。外置目录与账号审计入口分别放行实际购物车工作负载。在目录客户端信任库追加购物车签发根，保留原调用方。指定购物车镜像后启用服务。
5. 员工在[选购菜单](../base/examples/README.md)独立授予读、写。统一成员网关需设置具体 `gateway.portalHost` 和匹配的 `services.cart.memberSite`，独立成员站沿用各自站点绑定。仅开放本人购物车 `get`、`change` 两个 POST。可用 `services.cart.config.extra.disabledWrites: true` 暂停修改并保留查询。

6. 配置 `temporal.address`，预建 release 所在命名空间同名的 Temporal 命名空间。按项目核对[清理计划和队列消费者](../../../backend/shared/cart/README.md#账号清理与运行核对)。禁止不同购物车库共用队列。停用前暂停所属计划，重新启用时复核运维暂停状态。

购物车可独立运行。当前仅提供交易端选择查证、暂留、查询结果、消费和释放的服务端接口，未接入交易结账。停用前核对所有暂留的消费或释放结果，保留订单来源回执、数据库和专用证书。

## 库存部署

[库存示例](../examples/inventory-shared-values.yaml)在同一 release 启用目录和库存。员工从通用租户管理台办理。独立员工站与成员站没有库存入口。启用库存会同时部署内网预留和发运接口。交易、支付和订阅购买须由各自服务另行启用。

1. 先按 [Base 交易服务入站](../base/README.md#交易服务入站)授权访问 10004、10006、10012、10017。核对订阅服务的 `tenantValidity.allowedIssuers` 包含 `shared-inventory`。自定义清单需与原名单合并并重启订阅服务。所有服务使用同一个 `project`。
2. 目录和库存使用同版镜像和独立 MySQL 8.4 库。先通过受控账号初始化库存十九表，核对 `utf8mb4_0900_bin` 和 UTC。运行配置保留 `data.noCreateSchema: true`，只授予库存本库 SELECT、INSERT、UPDATE。在 `shared-inventory-runtime` 的 `config.yaml` 配置 `data.database.source`、`data.secret` 及审计。
3. 在库存 Secret 提供入站 `service.crt`、`service.key` 和 `ca.crt`，服务端名称为 `shared-inventory`。入站只允许同一 release 的 `shared-trade` 和 `shared-fulfillment` 工作负载访问 10119，禁止通过员工或成员网关转发。`ca.crt` 合并这两个调用方的客户端签发链，交易和履约用各自完整的 SPIFFE 服务身份，按方法独立授权。独立提供出站 `catalog-client.crt`、`catalog-client.key` 和 `catalog-ca.crt`。客户端证书按本环境信任域签发 `shared-inventory` 工作负载身份，服务端名称为 `shared-catalog`。目录 Secret 的 `ca.crt` 应信任库存客户端签发链并保留已授权交易和支付来源。交易或履约不在同一 release 时须另建精确限定其命名空间和实例的入站策略。目录与库存不同 release 时显式指定 `services.inventory.config.services.shared-catalog`，另在目录侧开放该库存工作负载至 10116 并启用同等证书校验。
4. Base Chart 的 `storageClients` 放行 `shared-inventory`。通过 `services.base-static` 调用 10004，库存服务不持有对象存储密钥。库存 Pod 还需能访问对象存储内网下载地址以复验归档凭证。浏览器上传和预览只使用短期 HTTPS 地址。
5. 单人调账默认关闭。显式开通时在 `services.inventory.config.extra.singleOwnerAdjustment` 同时配置 `perEventLimit` 和 `dailyLimit`。二者按库存品基础单位取正整数，单次不高于当日，当日不超过一万亿。核对每个运行副本的上限一致。仅设置平台上限不能代替租户政策和员工授权。停用时移除整个配置项。
6. 检查租户员工登录、已授权网点、收货凭证和日核。若商品与库存服务无法互认，先检查双方证书与来源名单。若员工操作返回 `SUBSCRIPTION_UNAVAILABLE`，检查 10011 的实际授权及项目配置。上线后才按需授权员工。停用时先撤下入口，停止全部写入，再按[同点恢复验收](../../../docker/acceptance/inventory/README.md)验证空库恢复。

## 租户财务部署

1. 设置 `services.finance.enabled: true`、指定镜像。使用独立空库并完成迁移，在 `shared-finance-runtime` 的 `config.yaml` 提供业务库、`data.secret`、审计与运行凭据。按[服务运行要求](../../../backend/shared/finance/README.md#运行与恢复)配置 Redis、Temporal、私有存储、租户有效期及员工授权。成员、平台和工作台不代理财务管理路由。
2. 启用同一 release 的目录、交易、支付、履约、发票。对于远端依赖，在 `services.finance.config.services` 下按 `shared-<服务名>` 明确指定地址，另核对对端网络入站。财务运行时 Secret 根目录按 `catalog`、`trade`、`payment`、`fulfillment`、`invoice` 五个前缀各提供 `<前缀>-client.crt`、`<前缀>-client.key`、`<前缀>-ca.crt`。客户端 URI SAN 对应工作负载 `shared-finance`，服务端名分别为 `shared-<前缀>`。五个目标各自提供 `service.crt`、`service.key`，在本服务的 `ca.crt` 保留原有调用方并加入财务客户端的信任根。
3. 源服务只在各自运行时 Secret 中配置接收租户和凭据。按[上游授权清单](../../../backend/shared/finance/README.md#运行与恢复)为交易、履约、发票配置 `extra.financeReader`，为支付设置相同的部署项目及 `extra.owners.shared-finance`。图表的入站放行不授予业务读取权。先同步目标端配置，再启动财务工作负载，按来源验证租户和视角。跨 release 额外入站策略只允许指定调用工作负载和对应端口。

## 交易入站策略

开放 `services.trade.memberSite` 前，先向强验证的审计入口登记成员来源和 `shared-trade` 只读账号状态证书。显式设置 `services.trade.config.services.base-audit-accounts`，在 `shared-trade-runtime` 放置 `account-client.crt`、`account-client.key` 与 `account-ca.crt`。服务端名称为 `base-audit`。仅员工采购和订阅无需开通。交易内部 `PreviewReturn` 不注册 HTTP，当前网络策略继续关闭 10117 业务入站，售后上线时单独配置双向认证与入站范围。

目录 `ca.crt` 应包含各获准调用方的客户端信任根。履约使用独立客户证书和 URI SAN `spiffe://<信任域>/service/shared-fulfillment`，客户端仅信任目录服务端 CA。不得将此证书的签发根加入支付服务。目录按方法、动作、员工及店点、销方绑定期再次核验，不能凭网络通行读取交易、库存或财务信息。

**人工履约工作台**　设置 `services.fulfillment.enabled: true`，并启用目录或显式填写 `services.fulfillment.config.services.shared-catalog`。与同版交易一同部署，不在 Secret 或自定义配置覆盖 `server.httpManage`。各店首次销售人工服务前须配置接单方式及服务时限。按次商品须额外设置 `services.trade.config.extra.perUnitService: true`。

在 `shared-fulfillment-runtime` 除入站密钥外，单独提供 `catalog-client.crt`、`catalog-client.key` 和 `catalog-ca.crt`。客户端检查目录服务端名 `shared-catalog`。启用工作台会为同一 release 的目录打开强制双向认证。外置目录另行放行本部署、配置信任并保留已有调用方。员工按原单办理，订单归属和经营权限由目录 10116 复核。配置 `gateway.manageHost` 后只开放履约 Manage 的工单、自提和退回 POST，路径见 [HTTP 清单](http-routes.yaml)。无成员端入口。停用前先停派、确认在途及证据已处置，再成组备份履约表，停用路由并撤销不再需要的证书和入站许可。

**履约财务读取**　默认不开放。先核验接收租户范围，再在 `shared-fulfillment-runtime` 的 `config.yaml` 设置[财务授权](../../../backend/shared/fulfillment/README.md#财务只读取数)的 `extra.financeReader`，务必在所有副本使用同一签名密钥。Chart 拒绝通过普通配置下发。将财务客户端独立签发根加入入站 `ca.crt`，保留交易签发根。财务工作负载的证书 URI SAN 末段为 `/service/shared-finance`。按实际命名空间和实例单独应用[财务入站策略](../examples/fulfillment-finance-ingress.yaml)，只允许 TCP 10118。撤权时删除该策略、移除财务授权和专用签发根，再重启核验。无需员工路由或 IAM 操作。

**网点自提**　`services.fulfillment.config.extra.pickupFulfillment` 默认关闭。设为 `true` 时启用同一发布的库存服务，或指定 `services.fulfillment.config.services.shared-inventory` 的内网地址。图表为履约注入访问 `shared-inventory:10119` 的 `extra.inventoryTLS` 路径。在 `shared-fulfillment-runtime` 单独提供 `inventory-client.crt`、`inventory-client.key`、`inventory-ca.crt`。客户端证书使用履约工作负载 URI SAN，信任根与目录及订阅分别配置。库存须信任交易和履约客户端，外置库存只放行实际工作负载。关停前先停止新派单，核清原出库、封闭和交接差异。

设置 `commerce.enabled: true`、启用订阅购买、或在同一 release 中同时启用交易与履约，均会为已启用的交易相关服务生成下表策略和证书文件引用。独立部署履约也始终生成履约策略。库存、履约和购物车分别启用时，Chart 为该服务单独生成策略，为同一 release 的目录启用双向校验并允许该服务访问 10116。其他服务和独立部署的非托管目录、交易、支付沿用各自原配置。集群 CNI 必须支持 NetworkPolicy。

| 目标 | 来自 `gateway.namespace` 的 TCP 端口 | 同一命名空间、同一 release 的内网工作负载 |
| --- | --- | --- |
| shared-catalog | 11116、12116 | `shared-trade` 经 10116 核价、查授权、核验销方、店铺绑定与财务权限，启用库存时 `shared-inventory` 经 10116 核验店点与货主。`shared-fulfillment` 核验员工履约经营范围，`shared-cart` 仅核验本次选品 |
| shared-cart | 11120、12120 | `shared-trade` 经 10120 调用 `ResolveSelection`、`HoldSelection`、`GetSelectionHold`、`ConsumeSelection`、`ReleaseSelection` |
| shared-inventory | 11119 | `shared-trade` 经 10119 查询可售、预留、查回、确认或释放。`shared-fulfillment` 经同一端口发运、封闭原动作、登记退回或查证流水 |
| shared-payment | 11111、12111 | `shared-trade` 经 10111 提交与核验商户用途授权、发起与查证付款 |
| shared-trade | 11117、12117 | 启用售后后，同 release 的 `shared-aftersale` 经 10117 核验原单、办理分项处置和查询回执 |
| shared-aftersale | 11122、12122 | 10122 仅探测 |
| shared-finance | 11124 | 10124 仅探测。财务经 10116、10111 核实权限，经 10117、10111、10118、10123 读取所授权的经营事实 |
| shared-invoice | 11123、12123 | 启用财务后 10123 仅对财务开放取数。发票使用 10116 复核原销方和员工经营范围、10117 核对原单和票额 |
| shared-fulfillment | 11118 | `shared-trade` 经 10118 派单、履约查证。履约经 10116 核实原单员工经营权 |

按实际网关所在命名空间配置 `gateway.namespace`，外部管理路由时也需要此值。网络策略只限制监听端口，域名、签名回调和员工、成员路径仍由网关控制。交易的目录、支付、履约依赖需随 release 启用，已有外置服务在 `services.trade.config.services` 显式填写对应服务的地址。外置服务须单独限制来源和验证调用方证书。

在 [Base 交易入站](../base/README.md#交易服务入站)配置 `commerce.enabled` 或 `subscriptionPurchase.enabled`，由 Chart 按各自依赖放行审计、租户和两套 IAM。目录、库存、支付、交易的 10011 核验权限仍取决于 Base 的 `allowedIssuers`。履约默认仅需要审计和按需启用的订阅商业入口，工作台另需业务 IAM、租户服务和目录。若设置出站隔离，另按[服务清单](catalog.yaml)放行成员、Temporal 等依赖。

**核对现有调用方**　启用上表策略前，检查两类需要额外授权的部署。以下独立策略由环境按需维护，Chart 不会自动安装。

- 支付还向其他业务提供 gRPC 时，逐个核对支付运行 Secret 中的 `extra.owners` 和客户端证书。按[支付业务来源示例](../examples/payment-owner-ingress.yaml)仅向已授权的调用方开放 TCP 10111。示例中的 `business-sales` 来自[支付配置示例](../../../backend/shared/payment/configs/examples/zz-deployment.yaml.example)。
- 交易与下游分属不同 release 时，即使同一命名空间也须另行授权。单独安装的履约可按[独立交易来源示例](../examples/fulfillment-external-trade-ingress.yaml)允许指定的交易实例访问 TCP 10118。若目录或支付也分开安装，分别复制该示例，更换策略名、目标命名空间和目标实例，并将目标服务及端口成对改为 `shared-catalog` 与 10116 或 `shared-payment` 与 10111。交易仍须持有 `shared-trade` 工作负载证书。

拆分部署时，同一网关的 Shared 路由只交给一个 release 同步。其他 release 设置 `gateway.managed: false`，避免同名 `shared-routes` 资源冲突或不同 release 相互清理路由。未开启工作台时独立履约无需 HTTP 路由。外部维护的支付回调或业务入口仍须单独核对域名、路径、来源和回调地址。

逐项替换来源和目标的命名空间、实例与服务标签。来源的两个选择器须在同一个 `from` 条目中。已有入站隔离时，先追加所需规则并验证调用，再升级。此前没有隔离时，首条选中该 Pod 的策略会同时限制其他入站流量。先在一份临时策略中合并上表所需来源和全部例外，核实允许范围后再启用隔离。待 Chart 和独立策略都已生效，验证网关、交易和既有调用方能访问，其他来源被拒绝，再移除临时策略。停用调用方时同步撤下独立策略与业务授权。

**从手工策略升级**　先备份原规则，比较 `helm template` 与集群中所有命中相同 Pod 的策略。Shared 新规则命名为 `shared-<服务>-commerce-ingress`，Base 直接扩展现有审计、IAM 和租户服务的策略。保留原策略完成升级，无需强行接管同名对象。若原有来源更窄，先将差异纳入部署计划，避免叠加规则扩大访问。确认新规则已生效并验证派单、查证、审计及拒绝越权访问后，逐项撤下已被替代的手工策略，包括旧 `shared-fulfillment` 与 `base-audit-fulfillment`。NetworkPolicy 按允许集合并集生效，仍保留的宽泛策略会抵消新限制。回退到旧 Chart 前先恢复原策略，避免隔离空窗。

## 履约与交易联动

1. 为每个项目准备独立的履约库，使用 `utf8mb4_0900_bin` 和 UTC 时间。先用受控初始化账号建表，运行账号仅能访问履约库，保留 `data.noCreateSchema: true`。在 `shared-fulfillment-runtime` Secret 的 `config.yaml` 配置数据库、服务密钥和审计。向同一 Secret 放入服务证书 `service.crt`、私钥 `service.key` 和用于验证交易客户端的 `ca.crt`。服务证书 DNS 名需与交易端配置的 SNI 一致。
2. 核对 [Base 交易入站](../base/README.md#交易服务入站)的 `sharedNamespace`。在 Shared 启用 `services.fulfillment.enabled` 并指定 `services.fulfillment.image`。TCP 探针就绪后，仍须用交易服务的证书实际验证派单和查证。仅手工部署时需另放行履约到 IAM、租户、目录的入站，参考[履约入站](../examples/fulfillment-ingress.yaml)和[审计入站](../examples/fulfillment-base-values.yaml)。
3. 更新 `shared-trade-runtime`。交易客户端证书的 SPIFFE 服务身份必须是 `shared-trade`。托管交易时 Chart 自动注入下列默认引用，文件放入交易自己的 Secret。可在 `services.trade.config.extra` 覆盖完整证书组，每组须同时提供证书、私钥和 CA 路径。已有 `services.trade.config.grpcClientTLS` 时，未显式配置的组沿用该全局客户端。仅在运行 Secret 中配置了全局证书的旧部署，升级前须把非敏感文件引用写入上述 values，或在 Secret 中显式指定专用组。证书内容和私钥不得写入 Helm values。

```yaml
extra:
  commerceTLS:
    certFile: /run/service-secret/service.crt
    keyFile: /run/service-secret/service.key
    caFile: /run/service-secret/ca.crt
    serverNames: {shared-catalog: shared-catalog, shared-payment: shared-payment}
  fulfillmentTLS:
    certFile: /run/service-secret/fulfillment-client.crt
    keyFile: /run/service-secret/fulfillment-client.key
    caFile: /run/service-secret/fulfillment-ca.crt
    serverNames: {shared-fulfillment: shared-fulfillment}
```

升级前对照服务端证书的 DNS 名核对上面两组 `serverNames`。[gRPC 客户端](../../../backend/api/rpcclient/client.go)优先使用逐服务名称，其次才取 `serverName`。旧 Secret 若只指定 `serverName` 或依赖连接地址，须确认合并后的短名与证书相符。使用完整域名签发的证书，应逐个填写实际证书名，并在切流前验证核价、支付查询与履约查证。

首次启用独立履约前，停止旧交易入口和后台 Worker，使用独立新库。先部署履约并验证工作负载身份，再成组切换交易服务、Worker 和前端。禁止新旧交易写入方混跑，不迁移历史数据。换证后重启对应工作负载。停用前先停止新接单并核对在途派单、交付与售后命令，保留两端业务库及回执。

## 官方店订阅购买

先准备[订阅商业入口](../base/README.md#官方店订阅商业入口)。在 `shared-catalog-runtime`、`shared-trade-runtime`、`shared-fulfillment-runtime` 分别放入客户端证书 `commerce.crt`、私钥 `commerce.key`、专用服务端 CA 公钥 `commerce-ca.crt`。每份客户端证书仅给所属工作负载使用，配置 clientAuth 和唯一 URI SAN `spiffe://oipivot.local/service/<服务名>`，例如 `spiffe://oipivot.local/service/shared-trade`。项目和环境之间不得共用签发根或客户端私钥。保留原有目录、支付、履约等交易专用双向 TLS 配置。

```yaml
subscriptionPurchase:
  enabled: true
  # 默认使用本环境 Base 命名空间。其他拓扑覆盖此项，保留证书名 base-subscription。
  # address: base-subscription.dev-base.svc.cluster.local:13011
```

此开关同时启用上述交易入站与 mTLS 配置，仅给已启用的目录、交易和履约注入 `services.base-subscription-commerce` 与 `extra.subscriptionTLS`，不修改期限核验的 `subscriptionAddress`。目录同时要求交易入口开启 mTLS，默认读取本服务 Secret 中的 `service.crt`、`service.key`、`ca.crt`，保留原有专用证书路径时须在运行配置覆盖。支付仍无订阅商业权限。若配置出站网络策略，应允许三个客户端连接对应 Base 命名空间的订阅端口 13011。按实际证书查证选品、预览和交付权限，确认各调用方不能越权执行其他操作。

## 支付部署

默认关闭。启用前锁定 `services.payment.image`，预先迁移独立支付库，配置 `redis.address`，在 `temporal.address` 对应的集群创建与 release 命名空间同名的业务命名空间。保留既有环境的业务队列和工作流命名空间。Chart 默认 `data.noCreateSchema: true`。同一环境部署平台、业务两套 IAM 及 base-audit、base-tenant。

在 `shared-payment-runtime` Secret 的 `config.yaml` 中按[支付示例](../../../backend/shared/payment/configs/examples/zz-deployment.yaml.example)提供 32 字节 `data.secret`、MySQL DSN、Redis 密码、审计配置及必要的证书路径和授权。文件引用改用只读挂载目录 `/run/service-secret/`。Secret 最后加载，勿覆盖 Chart 的认证、回调和存储地址。

通用直联可独立部署。仅给明确核准的业务服务提供 `extra.owners`，逐一限制目标租户、动作、`payerTypes` 和 `directChannelIDs`。只为原单查退保留的凭据不得重新开放新收。无需目录、交易或额外交易唤醒配置。

使用交易联动时单独登记 `extra.owners.shared-trade`，对照交易的实际 Temporal 配置按需填写 `wake`。默认队列为 `shared-trade`、工作流 ID 为 `shared-trade/drain-work`、类型为 `DrainWork`、信号为 `payment-changed`。消息仅提示交易按原键查证，丢失时由交易巡检补查。

交易服务核验销方、收款绑定与原经营期的店铺财务权限。支付只接受经过交易服务核权的内网请求，退款等关键结论还需支付员工入口的单次本人确认。支付无需目录客户端证书和 10116 网络准入。

支付的整个 gRPC 监听（含历史业务 RPC）强制双向 TLS。Secret 同时提供 `service.crt`、`service.key` 和用于验证客户端证书的 `ca.crt`，调用方使用匹配 SPIFFE 服务名的证书。Chart 固定设置 `OIPIVOT_REQUIRE_GRPC_MTLS=true`，合并配置后若证书缺失、不可读或失效配置导致监听无法校验客户端，进程拒绝启动。`services.payment.config` 仅接受 `data.noCreateSchema` 布尔值。保留原密钥，更新 Secret 后滚动重启。

| 托管 HTTPS 入口 | 权限和路径 |
| --- | --- |
| `gateway.manageHost` | 租户员工 `/api/shared/payment/portal/` 清单内 POST，包括 `partner/alipay/{start,refresh}` 和 `merchant/grant/{detail,set}`，经业务 base-iam 核验会话和操作。可用 `services.payment.routes.portal=false` 撤下 |
| `services.payment.platformHost` | 固定平台租户 1000，经 platform-base-iam 分别授权。排障 `order/inspect` 另需 `extra.supportTenants`，特约商户管理 `partner/{list,approve,exit}` 分别查看、核准、办结解约。可用 `routes.manage=false` 撤下 |
| `services.payment.callbackHost` | 前缀 `/api/shared/payment/callback/` 下仅允许 POST 到 `<channelID>/<configVersion>`、`wechat/partner-applyment` 和 `alipay/revoke`，GET 到 `alipay/authorize`。Chart 据此生成 HTTPS `extra.callbackBaseURL`。保留原始正文与厂商签名头，剥离身份和令牌，由支付服务核验授权状态或渠道签名。可用 `routes.callback=false` 一并撤下 |

在支付宝开放平台配置授权回跳地址 `https://<callbackHost>/api/shared/payment/callback/alipay/authorize` 与应用网关地址 `https://<callbackHost>/api/shared/payment/callback/alipay/revoke`。回跳保留原始查询串，撤销仅读取表单正文。所有入口的访问日志、错误诊断和追踪均须排除查询串、表单和 Referer。使用[网关日志格式](../gateway/values.yaml)中的 `$uri`，禁止记录 `$request`、`$request_uri` 或 `$args`。

在微信支付合作伙伴平台订阅「特约商户进件状态变更通知」时，订阅地址填 `https://<callbackHost>/api/shared/payment/callback/wechat/partner-applyment`。使用本环境的支付回调域名，不加查询参数或末尾斜杠。若仅停用进件通知，在微信侧取消该主题订阅，保留在途支付与退款回调。

以上域名和 `gateway.portalHost` 使用互不相同的具体小写域名。未指定的入口不开放。网关需在 APISIX 终止 TLS 并启用与 Base 站点相同的 `serverless-pre-function` 插件。外部管理网关时自行提供对应回调地址和同等限制。网络策略只允许受控网关连接两个 HTTP 端口，10111 仅放行已授权的内网工作负载。成员本人及员工代表机构付款均从交易服务进入。

按[交易托管支付](../../../backend/shared/payment/README.md#交易托管支付)配置卖方及服务动作授权，平台为目录核准的 `sellerPartyID` [配置直联渠道或核准签约商户](../../../backend/shared/payment/README.md#平台直联与店铺收款)。获权店员按店和支付方式绑定当前销方的商户并开启收款，店铺财务权限与商户总账权限分开授权。停收新单时仅关闭相应店铺的收款绑定，在途资金结清前保留原授权、历史版本密钥、回调入口和 Temporal 巡检。

## 日历部署

[独立日历示例](../examples/calendar-shared-values.yaml)启用日历和成员服务。替换示例域名、Redis 地址和镜像，准备独立的 `shared-calendar-runtime` 和 `shared-member-runtime`。日历数据库连接使用 UTC 和 `parseTime=true`，保留原日历密钥。员工日历和单位排程按[员工日历授权说明](../../../frontend/project/tenant-web/README.md#我的日历与单位排程)配置。

日历服务通过 10114 调用成员服务的 `ValidateActiveMembers`，仅需把 `shared-calendar` 追加到 `services.member.config.extra.allowedMemberValidationCallers`。Helm 叠加配置时会覆盖整个数组，已有任务、运营和项目的环境应先合并为 `[shared-task, shared-operations, shared-project, shared-calendar]`，同时保留本站其他授权。成员枚举和明文读取保持原授权范围。启用默认拒绝网络策略的集群还需允许日历访问[服务清单](catalog.yaml)中登记的内网依赖。

## 项目协作部署

在下方任务示例之后叠加 [Base 项目授权](../examples/project-base-values.yaml)、[Shared 项目配置](../examples/project-shared-values.yaml) 和 [项目入站策略](../examples/project-ingress.yaml)。示例按 `dev-base` 与 `dev-shared` 分离。合并列表时保留其他已授权工作负载。任务 10107 另允许项目 Pod。单独启用项目时应用示例中的项目 HTTP 策略。联用 AI 时，项目入站改由 Chart 管理，勿叠加该段，11115、12115 仅放行网关，10115 仅放行同一命名空间、同一次发布的 AI Pod。已有默认拒绝策略的集群还须按[服务清单](catalog.yaml)放行项目到成员、审批、评论和 AI 的内部端口。

同一次发布启用项目和 AI 后，由 Chart 注册项目到 AI 的 15105 和 AI 回查项目的 10115。两端各自的运行 Secret 提供 `project-ai.crt`、`project-ai.key` 和 `project-ai-ca.crt`，独立于模型与知识库。每个服务只持有自己的私钥，证书同时允许客户端和服务端用途，DNS SAN 为本服务名，URI SAN 形如 `spiffe://oipivot.local/service/shared-project` 或 `spiffe://oipivot.local/service/shared-ai`。不要将项目加入 `shared-ai.extra.boundCallers`。单独启用任一端，或设置 `services.project.config.services.shared-ai` 为空字符串时，Chart 不装配这对通道。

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
