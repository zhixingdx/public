# Base 服务

一个 Helm release 管理一个环境的 20 个基础服务。每个服务有独立的启用开关、Deployment、ClusterIP Service 和运行凭据。平台和租户的 IAM 可以使用同一个镜像运行两个实例。每个命名空间安装一份，例如 `base`、`dev-base` 或 `test-base`。

全部实例的配置见[完整 values 示例](../examples/base-values.yaml)。通过 `helm get values base -n dev-base` 可回读集群当前的环境参数。

服务容器默认请求 `25m` CPU 和 `64Mi` 内存。通过 `resources.requests` 统一调整，或在 `services.<服务>.resources.requests` 和 `platformIAM.resources.requests` 按字段覆盖，未指定的字段沿用全局值。`wait-dependencies` 初始化容器固定请求 `5m` CPU 和 `8Mi` 内存。服务 Deployment 只渲染 `requests`，即使 values 中提供了 `limits` 也会忽略。

审批访问工作流须用统一 mTLS。见[主端口与混合环境部署示例](../examples/approval/README.md)。混合环境先限制工作流 Pod 的入站端口，再启用审批专用监听。

## 安装和升级

环境 values 示例只启用审计服务。

```yaml
# 此示例没有部署订阅服务，明确关闭审计 Portal 的租户有效期校验。
tenantValidity:
  disabled: true
shared:
  mysql: mysql.example.internal:3306
  auditProject: example-dev
  auditDestination: general-30d
  collector: audit-collector.audit.svc:4317
services:
  audit:
    enabled: true
gateway:
  manageHosts: [admin-api.dev.example.com]
  portalHosts: [api.dev.example.com]
```

先创建目标命名空间并准备下表中的 Secret。将实际域名、云服务地址和镜像版本写入本环境的 values 文件，持续使用同一份文件升级。使用镜像摘要可以复现一次发布。空域名列表表示只提供集群内部访问。

```sh
helm upgrade --install base deploy/k8s/base -n dev-base -f dev-values.yaml --wait --timeout 10m
kubectl -n dev-base get deployments,services
kubectl -n dev-base logs deploy/base-audit -c wait-dependencies
```

| Secret（在 release 命名空间） | 内容与使用方 |
| --- | --- |
| `base-<服务>-runtime` | `config.yaml` 是服务最后加载的 YAML，包含该服务专用 MySQL DSN、服务密钥及其需要的 Redis、存储等凭据。可通过 `services.<服务>.existingSecret` 指定名称。 |
| `platform-base-iam-runtime` | 平台 IAM 专用库和密钥。通过 `platformIAM.enabled` 启用。Chart 合并后强制设置平台实例 `tenantValidity.disabled: true`，请勿在最后加载的运行 Secret 中覆盖。租户 IAM 使用 `base-iam-runtime`。 |
| `base-audit-client` | 供审计服务向 Collector 投递的 `ca.crt`、`tls.crt` 和 `tls.key`。项目及目的地必须匹配 Collector。跨命名空间部署时，由环境的凭据分发流程同步客户端 Secret 的续期，并滚动重启审计服务。 |
| `base-route-admin` | 路由 Job 从 `admin` 键读取 APISIX 凭据。凭据保存在当前命名空间，业务容器没有挂载。 |

MySQL 管理员在安装前给每个服务创建独立数据库和同名账号，只授予该账号对本库的权限。数据和运行凭据均独立于 Helm 生命周期。dev 环境采用 `dev-base-audit`、`dev-base-user` 等名称，第二个 IAM 实例使用 `dev-platform-base-iam`。CRDT 当前不连接 MySQL，可以只在 Secret 的 `mysql.dsn` 键预留连接串，保持 `config.yaml` 为空对象。

## 启动依赖

[依赖表](catalog.yaml)给出服务实际监听的端口、需要先就绪的服务以及基础设施地址。安装时会先检查每个启用服务所需的上游是否也已启用，或是否在 `shared.services` 指定了外部 gRPC 地址。Kubernetes 可以并行创建所有 Deployment。每个 Pod 的 init container 会等待自己列出的上游 Service 有可连接的就绪端点，随后才启动主程序。单轮等待总计约四分钟，超时后由 Kubernetes 重试。运行中的上游发生重启时，由业务连接重试及就绪探针处理。

例如 `artifact` 等待 `audit`，`static` 再等待 `artifact`。平台 IAM 等待 tenant、user、safe 和 audit，租户 IAM 再等待平台 IAM 和 safe。鉴权回调等运行期调用保留为普通服务地址，避免形成相互等待。TCP 连通只证明有监听端口，数据库授权、存储凭据、Temporal 命名空间及各业务专属配置仍需分别就绪。

## 租户有效期

Base 和 Shared 使用[相同的环境参数](../README.md#租户有效期)。[服务目录](catalog.yaml)仅标记在代码中接入中间件的服务。默认使用本地缓存，平台 IAM、平台管理接口和整个租户服务不检查订阅。员工审计查询仍受期限控制，审计服务不会在启动时等待订阅服务。启用任何接入服务时需同时启用 `services.subscription.enabled`、提供已部署的订阅地址，或明确关闭校验。订阅核验发生在业务请求中，不进入初始化等待列表，避免审计、租户目录和订阅服务相互等待。

- 使用同一 release 时，地址自动取 `base-subscription.<当前命名空间>.svc.<clusterDomain>:10011`。独立部署时使用 `subscriptionAddress`，未设置时也可使用已有的 `shared.services.base-subscription` 地址。
- [默认授权清单](values.yaml)位于 `services.subscription.config.tenantValidity.allowedIssuers`，仅供订阅服务使用。可按实际业务覆盖整个列表。Chart 根据其中的 `shared-*` 服务名生成限定来源命名空间和工作负载的入站规则，仅开放 TCP 10011。来源命名空间默认为 `<环境>-shared`，可通过 `sharedNamespace` 指定。关闭核验端或清单中没有 Shared 调用方时不会生成这条规则。运行 Secret 不要覆盖清单，以免与网络策略不一致。
- JWT 模式只给 `base-subscription-runtime` 提供 `signer.pem`，业务服务的运行 Secret 只提供 `verifier.pem`。订阅服务读取 `tenantValidity.key` 即可签发，签发端无需配置 `mode`。仅部分调用方启用 JWT 时，在订阅服务运行 Secret 的 `config.yaml` 中指定 `tenantValidity.key: file:///run/base-secret/signer.pem`。

## 官方店订阅商业入口

默认关闭。使用独立项目和环境的 CA，服务端证书设置 DNS 名 `base-subscription` 和 serverAuth。把服务端证书、私钥和专用客户端 CA 公钥分别写入 `base-subscription-runtime` 的 `commerce.crt`、`commerce.key`、`commerce-ca.crt`。保留原有期限核验和访问租户服务的双向 TLS 配置。示例中店铺须已创建，ID 替换为实际值。

```yaml
services:
  subscription: {enabled: true}
subscriptionPurchase:
  enabled: true
  shops:
    - {realm: default, sellerTenantID: "10000", shopID: "shop001"}
```

此开关为订阅 Service 和容器增加 TCP 13011。默认 NetworkPolicy 只允许 `sharedNamespace` 下的 `shared-catalog`、`shared-trade`、`shared-fulfillment` 工作负载访问，网关、同命名空间 Pod 和期限核验清单不自动取得商业权限。`services.subscription.extraIngress` 必须显式指定其他端口，Chart 拒绝覆盖 13011 的全端口、端口范围和命名端口规则。启用前核对集群 CNI 支持 NetworkPolicy，并检查其他叠加策略。按[Shared 部署说明](../shared/README.md#官方店订阅购买)配置客户端并重启。更换证书须重启所属工作负载。停卖时保留开关并清空 `shops`，处理完在途订单和退订后再停用端口。

## 独立站点与成员服务入站

员工站由 `services.tenant.config.extra.siteDomainSuffix` 指定员工域名后缀。成员站的后缀由 [Shared 的 frontend 服务](../shared/README.md#独立成员站)单独配置。两者可以共用域名后缀，分别由 `-t`、`-m` 标签区分。按实际原始租户 ID、渠道、域名部署各自的 [Web 入口](../web/README.md)，同一个域名只能有一个归属。

独立成员站使用 Base 的 `memberSite.enabled: true`。该项默认关闭，仅向 `sharedNamespace`（默认 `<环境>-shared`）中匹配下表标签的工作负载开放指定 gRPC 端口，不开通额外业务。已有的交易来源和各服务的 `extraIngress` 保留。

| 来源 Pod 的 `app.kubernetes.io/name` | Base 目标 |
| --- | --- |
| shared-frontend | base-tenant 10017 校验租户和渠道、base-iam 10006 员工管理、base-audit 10012 审计 |
| shared-member | base-safe 10003、base-static 10004、base-wechat 10001、base-iam 10006、base-audit 10012 |

两个工作负载都通过现有 `allowedIssuers` 核验 10011。按成员站密码登录的范围，额外的通行证绑定、私有媒体签名以及其他业务需独立配置相应上游和入站来源。该开关不会开放平台 IAM、通行证、订阅商业端口或授予应用层权限。使用独立部署的 Base 服务时，由其所属环境维护策略。

## 交易服务入站

启用订阅购买或设置 `commerce.enabled: true` 时，Chart 按[服务清单](catalog.yaml)中的 `commerceClients` 追加以下 gRPC 来源，保留每个实例已有的 `extraIngress`。每条规则同时核对 `sharedNamespace`（缺省为 `<环境>-shared`）和来源 Pod 的 `app.kubernetes.io/name`。业务和平台 IAM 共用镜像与端口，来源分别约束。外置 Base 服务的入站规则由所属环境维护。

| 目标 | 来自 Shared 的工作负载 |
| --- | --- |
| base-audit 10012 | shared-catalog、shared-trade、shared-payment、shared-fulfillment |
| base-tenant 10017、base-iam 10006 | shared-catalog、shared-trade、shared-payment |
| platform-base-iam 10006 | shared-payment |

单独打开 `commerce.enabled` 不启用 13011，不改变 10011 的 `allowedIssuers`。撤下订阅后保留普通交易时，Base 仍需设置该项。只需审计履约的独立部署可仅追加[履约审计规则](../examples/fulfillment-base-values.yaml)。上线前核对所有自定义规则，尤其检查平台 IAM 和业务 IAM，避免额外来源被其他策略放行。迁移顺序见[交易入站策略](../shared/README.md#交易入站策略)。

## 公共配置和服务覆盖

- `shared` 集中配置环境内共用的 OTLP、Collector、MySQL、Redis、Temporal、OpenSearch 和 S3 地址。`services.<服务>.shared` 可覆盖其中的值，例如租户 IAM 独用 Redis。Temporal 命名空间、Redis 前缀和搜索前缀默认包含 Helm 命名空间。请为不同环境分配不同的数据库、存储桶、Temporal 命名空间和审计项目。Redis 的独立数据库或实例应按业务的隔离需求配置。
- 加载顺序为镜像内的默认 YAML、Chart 的公共与服务专属配置、运行 Secret。公共业务配置写入 `shared.config`，单服务覆盖写入 `services.<服务>.config`。更新 ConfigMap 对应的 values 会触发滚动更新。更新通过 subPath 加载的运行 Secret 后，执行 `kubectl -n dev-base rollout restart deploy/base-<服务>`。
- `services.<服务>.secretMounts` 接受“目录名 → Secret 名”的映射，挂载在 `/run/<目录名>`。`env` 支持原生 Kubernetes env 列表。user、tenant 和两个 IAM 需要在各自运行 Secret 中提供 `fields.json`，user 和 IAM 还需要 `password.pem`。
- 部分服务在启动时检查审计事件的归属。按该环境实际的归属填写服务配置的 `extra.auditProducer.unscopedTenant`；Safe 和 Notify 的 `extra.project` 默认取环境标识。首次启动 Temporal Worker 之前，在目标 Temporal 创建 `shared.temporalNamespace` 对应的命名空间，并核对保留期。
- S3 公共配置填写 `shared.objectStore.endpoint`、`region` 和 `bucket`。Artifact 从运行 Secret 的 `artifact-s3` 文件读取存储凭据，Static 通过运行配置的 `extra.storage.platform` 取得专用密钥，其余直连服务通过 `data.objectStore` 读取。处理器、调用授权、OpenIM 身份等业务配置以相应服务的 `backend/base/<服务>/configs` 和 README 为准。
- 启用 NetworkPolicy 执行的集群中，除上述订阅核验、订阅商业入口、成员站和交易服务规则外，默认仅同一命名空间可以访问内网 gRPC。其他受信工作负载需要访问时，通过该服务的 `extraIngress` 增加 Kubernetes NetworkPolicy 规则，限定来源和端口。共享的生产者身份和凭据要按环境分别发放。

### 租户管理台菜单

首次部署普通租户 IAM 时，可在环境 values 后追加 `-f deploy/k8s/base/examples/tenant-console-menus.yaml`。IAM 在操作项和策略表均为空时导入管理台、员工工作台和个人菜单。员工可从工作台进入租户资料，通过个人菜单进入当前通行证的账号安全页。示例只提供菜单定义，各租户继续使用现有模块和员工角色授权。已经维护策略的环境请通过管理入口增补所需菜单；手动执行全量策略同步前，数据源必须包含该环境要保留的策略。

统计菜单预置为关闭。发布对目标租户可见的查询模板后，在管理入口给该菜单设置 `extra.statTemplateCode` 并启用。租户登录页从 `base-user` 的 `/api/base/user/portal/auth/config` 读取用户登录方式；员工登录后的菜单来自普通租户 IAM 的 `/api/base/iam/portal/my/menu`。

## HTTP 路由

路由 Job 在安装、升级和回滚时读取配置，使用网关的 `micro` 模板生成 `/api/base/<服务>/manage/*` 和 `/api/base/<服务>/portal/*`。只为实际开放的 HTTP 端口生成路由；CRDT Portal 支持 WebSocket。Job 从 Pod 的命名空间生成稳定 ID 和 Service DNS，例如 `dev-base.base-audit-manage`。不同环境应使用各自的域名，以免重复匹配同一个 Host 和路径。

通过 `gateway.manageHosts`、`gateway.portalHosts` 分别设置域名。平台 IAM 使用独立的 `platformManageHosts` 和 `platformPortalHosts`。单个服务可设置 `routes: {manage: false, portal: true}`。关闭服务、关闭某个入口或清空域名后执行升级，Job 会删除对应 ID 的已有路由。卸载前的 Job 会撤下本 release 的路由。若要彻底停用路由管理，先清空域名并成功升级，再设 `gateway.managed: false`。

## 同集群多环境

按环境创建命名空间，例如 `dev-base`、`test-base`、`poc-base`。数据库和账号使用 `<环境>-<部署名>`，例如 `dev-base-iam` 和 `dev-platform-base-iam`。MySQL SQL 语句用反引号引用带连字符的库名。各自的 Secret 只授予本库权限。

| 用途 | dev | test | poc |
| --- | --- | --- | --- |
| Base Redis DB | 0 | 5 | 10 |
| OpenIM 专用 Redis DB（环境 values 显式指定） | 4 | 9 | 14 |
| Temporal 命名空间 | dev-base | test-base | poc-base |
| OpenSearch 索引前缀 | dev-base_ | test-base_ | poc-base_ |

公共缓存键包含环境及部署名。部分服务自建 Redis 键，因此在共享的单机 Redis 上还需分配独立逻辑库。Redis Pub/Sub 跨逻辑库，CRDT 使用含环境标识的频道；OpenIM 的本地缓存频道也应包含环境。选择仅支持 DB 0 的集群版 Redis 时，各环境使用独立实例。S3 为每个环境分配私有桶及限桶凭据，路由使用该环境的 Host。审计还需按环境配置 Collector 项目、凭据和检索权限。

### 平台工作台同源入口

租户员工站点通过 `gateway.tenantSiteHosts` 设置独立域名，`gateway.tenantSiteRealm` 设置发布渠道（默认 `default`）。`tenant-http/<服务>.yaml` 列出每个入口的方法和相对路径，由当前命名空间的 Base release 同步。站点入口随服务及其 Portal 开关启停。 协作连接使用 `base-crdt` 原有的 Origin 校验，部署时在 `services.crdt.config.extra.crdt.allowedOrigins` 登记允许的站点来源（含 https）。

在环境 values 的 `gateway.platformSiteHosts` 填写平台站点域名。工作台使用 `/api/platform/base/iam/{manage,portal}/...`，APISIX 将其改写为平台 IAM 的原生路径。业务 IAM 保留 `/api/base/iam/{manage,portal}/...`。两个实例可通过同一域名分别提供管理和登录。域名需与通配 API 入口分开配置。

`platform-http.yaml` 按服务、监听器和 HTTP 方法列出可由平台调用的路径。路由同步时沿用服务开关、现有网关凭据及命名空间，平台服务按既有契约校验员工会话。平台管理请求由网关设置平台上下文，普通 IAM 门户和租户资料查询保留所选租户。新增平台功能时用工作台接口及 Compose 网关核对路径清单。

dev 发布时应用镜像使用 `registry/base-服务:dev`，清除服务单独设置的 digest。相同 tag 发布后，对变更服务执行 `kubectl -n dev-base rollout restart deploy/base-服务` 并等待 `rollout status`。IAM 镜像由两个实例共用，两者均需滚动更新。Pod 的 `imagePullPolicy: Always` 在新建 Pod 时解析 tag，验收时用运行中的 imageID 对照本次发布摘要。
