# Base 服务

一个 Helm release 管理一个环境的 20 个基础服务。每个服务有独立的启用开关、Deployment、ClusterIP Service 和运行凭据。平台和租户的 IAM 可以使用同一个镜像运行两个实例。每个命名空间安装一份，例如 `base`、`dev-base` 或 `test-base`。

租户 IAM 从 `shared.temporal` 与 `shared.temporalNamespace` 取得调度配置。安装前先创建对应的 Temporal namespace，默认使用 Release.Namespace。平台 IAM 不消费租户队列，不能挂载 workflow 配置。切换版本前核对[开通计划与回退步骤](../../../backend/base/iam/README.md#部署)。

[审计确认补投](../README.md#审计确认补投)复用上述连接，优先采用服务已有的 `workflow.hostPort` 和 `workflow.namespace`。平台 IAM 可从 `platformIAM.shared` 覆盖地址和命名空间，只启用独立的审计队列。启动前 `wait-dependencies` 会等待相应的 Temporal 端口可达。

全部实例的配置见[完整 values 示例](../examples/base-values.yaml)。通过 `helm get values base -n dev-base` 可回读集群当前的环境参数。

服务容器默认请求 `25m` CPU、`64Mi` 内存和 `64Mi` 临时存储，临时存储上限 `1Gi`。通过 `resources.requests` 和 `resources.limits.ephemeral-storage` 调整，`services.<服务>.resources` 和 `platformIAM.resources` 按字段覆盖。CPU 和内存仍只渲染请求。`wait-dependencies` 初始化容器固定请求 `5m` CPU 和 `8Mi` 内存。

以下服务单独配置临时存储，在 `/tmp` 挂载磁盘型 `emptyDir`。同一 Pod 内容器重启仍保留临时卷，删除 Pod 后卷内文件随之清除。

| 服务 | 临时存储请求 | 临时存储上限 | `tmpSizeLimit` |
| --- | --- | --- | --- |
| artifact | 2Gi | 26Gi | 24Gi |
| device、static | 512Mi | 9Gi | 8Gi |
| analysis | 256Mi | 5Gi | 4Gi |
| knowledge | 128Mi | 3Gi | 2Gi |

按并发任务数、输入、处理中间文件和输出共存的峰值调整 `services.<服务>.tmpSizeLimit`，在临时存储上限内另留日志和容器可写层的空间。自定义 `extra.temporaryDirectory` 或 `TMPDIR` 时确认仍在挂载路径内。核对节点可分配空间和 kubelet 的本地临时存储计量，超限时 Pod 可能被驱逐。升级时合入新版默认值，检查已有环境中此前被忽略的 `limits.ephemeral-storage`。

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

## 知识服务入站

启用 `services.knowledge.enabled` 后，按实际使用方配置 `services.knowledge.sharedClients`。默认空列表，跨命名空间接入可参考[整套示例](../examples/base-values.yaml)。每条入站规则同时匹配来源 `sharedNamespace` 和 Pod 的 `app.kubernetes.io/name`，只向所选调用方开放[清单](catalog.yaml)中直接依赖的 TCP 端口。订阅核验的 10011 独立受 `allowedIssuers` 控制。

| 调用方 | 直接访问的 Base 服务 |
| --- | --- |
| `shared-ai`、`shared-studio` 各自需要 | knowledge 10013、audit 10012、iam 10006、static 10004 |
| 仅 `shared-ai` 需要 | artifact 10014 |
| 仅 `shared-studio` 需要 | stat 10005、tenant 10017 |

知识服务的初始化检查与运行时共用工作流专用地址。按优先级依次读取 `services.knowledge.config.services.base-workflow`、`shared.config.services.base-workflow`、`shared.services.base-workflow`，最后使用同一 release 的 `base-workflow:14010`。外置工作流必须开放专用双向 TLS 监听器，不能填普通 10010 端口。若租户 IAM 在外部，还需用 `services.knowledge.config.extra.iamPortal` 指定受信任的 HTTPS 地址，供部门授权时确认有效性。详见[证书和运行凭据](../README.md#知识库与业务接入)。

知识 Pod 启动时不等待分析服务和工作室。未部署分析服务时默认关闭分析连接，同一 release 启用分析服务时默认地址为 `base-analysis:10015`。外置实例可在 `services.knowledge.config.services.base-analysis` 配置地址。启用视频前按[视频原件说明](../../../backend/base/knowledge/docs/preprocessing.md#视频原件)核对双向认证、调用许可、配方、费用和出站范围，分析服务证书需包含 `base-analysis` 的 DNS SAN。工作室取件默认连接 `sharedNamespace` 下的 `shared-studio:10208`。在 `services.knowledge.config.services` 显式将 `shared-studio` 或 `base-analysis` 设为空字符串可关闭对应连接。

## 租户有效期

Base 和 Shared 使用[相同的环境参数](../README.md#租户有效期)。[服务目录](catalog.yaml)仅标记在代码中接入中间件的服务。默认使用本地缓存，平台 IAM、平台管理接口和整个租户服务不检查订阅。员工审计查询仍受期限控制，审计服务不会在启动时等待订阅服务。启用任何接入服务时需同时启用 `services.subscription.enabled`、提供已部署的订阅地址，或明确关闭校验。订阅核验发生在业务请求中，不进入初始化等待列表，避免审计、租户目录和订阅服务相互等待。

- 使用同一 release 时，地址自动取 `base-subscription.<当前命名空间>.svc.<clusterDomain>:10011`。独立部署时使用 `subscriptionAddress`，未设置时也可使用已有的 `shared.services.base-subscription` 地址。
- [默认授权清单](values.yaml)位于 `services.subscription.config.tenantValidity.allowedIssuers`，仅供订阅服务使用。可按实际业务覆盖整个列表。Chart 根据其中的 `shared-*` 服务名生成限定来源命名空间和工作负载的入站规则，仅开放 TCP 10011。来源命名空间默认为 `<环境>-shared`，可通过 `sharedNamespace` 指定。关闭核验端或清单中没有 Shared 调用方时不会生成这条规则。运行 Secret 不要覆盖清单，以免与网络策略不一致。
- JWT 模式只给 `base-subscription-runtime` 提供 `signer.pem`，业务服务的运行 Secret 只提供 `verifier.pem`。订阅服务读取 `tenantValidity.key` 即可签发，签发端无需配置 `mode`。仅部分调用方启用 JWT 时，在订阅服务运行 Secret 的 `config.yaml` 中指定 `tenantValidity.key: file:///run/base-secret/signer.pem`。

## 评测资产与交证

`services.eval.enabled` 默认关闭。启用时为 [base-eval](../../../backend/base/eval/README.md) 提供独立数据库、Redis、Temporal 命名空间、平台和租户 IAM、租户、订阅与审计依赖。若覆盖订阅 `allowedIssuers`，保留 `base-eval`。平台管理 `11022` 与员工 Portal `12022` 由对应网关访问。

`base-eval-runtime` 需挂载 `config.yaml`、独立的字段保护文件 `eval-fields.json`、服务证书 `eval.crt`、私钥 `eval.key` 和客户端信任根 `eval-ca.crt`。`config.yaml` 提供数据库连接、`data.secret` 和租户有效期凭据。服务证书须匹配 `base-eval`，只信任 [Shared AI 交证客户端](../shared/README.md#评测执行端)。`10022` 的 NetworkPolicy 同时限定 Shared 命名空间与 `shared-ai` Pod，禁止通过 `extraIngress` 扩大。评测服务不持有模型或知识库调用凭据。

## 模型供给与点数

`services.model.enabled` 默认关闭。启用时须同一 release 部署 `services.subscription`。按[示例](../examples/base-values.yaml)配置数据库、Redis、租户和 IAM 等依赖，授予 `base-model` 核验租户有效期的权限。项目名称与 Shared 保持一致。额度、点价、凭据和可用范围按模型与订阅服务的业务配置管理。禁用新消费前先保留原单恢复通路，确认没有未结预占再移除工作负载。

| 入站 | 服务端运行 Secret | 客户端运行 Secret |
| --- | --- | --- |
| `base-model:10021` | `base-model-runtime` 的 `model.crt`、`model.key`、`model-ca.crt` | `shared-ai-runtime` 同名字段，独立客户端证书的 SPIFFE 工作负载为 `shared-ai` |
| `base-subscription:15011` | `base-subscription-runtime` 的 `credits.crt`、`credits.key`、`credits-ca.crt` | `base-model-runtime` 同名字段，独立客户端证书的 SPIFFE 工作负载为 `base-model` |

两条链路分别采用环境专属 CA，服务端证书的 DNS SAN 使用表中的服务名。服务运行 Secret 在 Base 挂载到 `/run/base-secret`，Shared 挂载到 `/run/service-secret`。更换证书后滚动更新。NetworkPolicy 仅放行表中的服务调用方。网关仅发布 [Manage](platform-http.yaml) 与 [Portal](tenant-http/model.yaml) 明列的 HTTP 操作，点数冲正须独立授权。部署 Shared 时同步配置 [模型客户端](../shared/README.md#模型客户端)。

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

## 支付

`services.payment.enabled` 缺省关闭。启用 [base-payment](../../../backend/base/payment/README.md) 需要 MySQL 独立库、Redis、Temporal、审计、租户及平台和租户各自的 IAM。默认核验租户有效期，覆盖订阅服务的 `allowedIssuers` 时请保留 `base-payment`。商户另付需核验凭证原件时才启用 `services.static` 或配置 `shared.services.base-static`。

```yaml
services:
  payment:
    enabled: true
    platformHost: platform.example.org
    employeeHost: staff.example.org
    callbackHost: payments.example.org
```

- 平台管理端 11023 固定使用平台 IAM 和租户 1000。租户管理台与员工工作台通过 12023 访问租户 IAM。分别允许与 `gateway.platformSiteHosts` 和 `gateway.tenantSiteHosts` 的对应站点同域，禁止与通用入口混用。通知及授权回跳使用第三个独立域名，外部入口均需 HTTPS。按[公开清单](payment-http.yaml)逐条放行。留空域名或设置 `services.payment.routes.manage`、`portal`、`callback` 中对应项为 false 可撤下入口。关闭网关托管时，自行维护相同的路径、签名请求头和授权回跳日志脱敏规则，并在运行时设置 `extra.callbackBaseURL`。
- 在 `base-payment-runtime` 或 `services.payment.existingSecret` 中提供 `service.crt`、`service.key`、`ca.crt` 和 `config.yaml`。证书服务名为 `base-payment`，只信任对应项目的调用方证书。配置参考[部署示例](../../../backend/base/payment/configs/examples/zz-deployment.yaml.example)，凭据改用 `file:///run/base-secret/文件名`。需包含数据库连接、服务密钥、审计归属、商户凭据与按需授权的来源。保留 Chart 注入的入口、mTLS 和工作流设置。支付不叠加 `shared.config`，`services.payment.config` 只接受 `data.noCreateSchema` 布尔值，默认 true，启动前应已完成建表。
- 支付的 10023 仅接受 mTLS。未启用电商时不向 Shared 放行。独立的直联业务需按[单一工作负载示例](../examples/payment-owner-ingress.yaml)登记来源并在运行时配置同一来源的租户、操作、付款人类型与渠道。启用电商后还需按实际调用配置 `shared-trade` 和 `shared-finance` 的授权，网络放行不授予业务权限。
- 单独运行时使用基础服务的 Temporal 命名空间，可在 `services.payment.shared.temporalNamespace` 提前指定。开启 `commerce.enabled` 或 `subscriptionPurchase.enabled` 时支付与交易必须连接同一 Temporal 集群和命名空间。支付自动采用 `sharedNamespace`，不继承全局 `shared.temporalNamespace`。首次部署时就应确定工作流归属，并核对交易唤醒队列、类型和信号。

## 交易服务入站

启用订阅购买或设置 `commerce.enabled: true` 时，Chart 按[服务清单](catalog.yaml)中的 `commerceClients` 追加以下 gRPC 来源，保留允许自定义入站的实例已有的 `extraIngress`。每条规则同时核对 `sharedNamespace`（缺省为 `<环境>-shared`）和来源 Pod 的 `app.kubernetes.io/name`。业务和平台 IAM 共用镜像与端口，来源分别约束。外置 Base 服务的入站规则由所属环境维护。

| 目标 | 来自 Shared 的工作负载 |
| --- | --- |
| base-audit 10012 | shared-catalog、shared-cart、shared-promotion、shared-aftersale、shared-invoice、shared-finance、shared-inventory、shared-trade、shared-fulfillment |
| base-tenant 10017、base-iam 10006 | shared-catalog、shared-cart、shared-promotion、shared-aftersale、shared-invoice、shared-finance、shared-inventory、shared-trade、shared-fulfillment（工作台） |
| base-payment 10023 | shared-trade、shared-finance |

单独打开 `commerce.enabled` 不启用 13011，不改变 10011 的 `allowedIssuers`。撤下订阅后保留普通交易时，Base 仍需设置该项。只需审计履约的独立部署可仅追加[履约审计规则](../examples/fulfillment-base-values.yaml)。上线前核对所有自定义规则，尤其检查平台 IAM 和业务 IAM，避免额外来源被其他策略放行。迁移顺序见[交易入站策略](../shared/README.md#交易入站策略)。

## 公共配置和服务覆盖

- `shared` 集中配置环境内共用的 OTLP、Collector、MySQL、Redis、Temporal、OpenSearch 和 S3 地址。`services.<服务>.shared` 可覆盖其中的值，例如租户 IAM 独用 Redis。Temporal 命名空间、Redis 前缀和搜索前缀默认包含 Helm 命名空间。请为不同环境分配不同的数据库、存储桶、Temporal 命名空间和审计项目。Redis 的独立数据库或实例应按业务的隔离需求配置。
- 加载顺序为镜像内的默认 YAML、Chart 的公共与服务专属配置、运行 Secret。公共业务配置写入 `shared.config`，单服务覆盖写入 `services.<服务>.config`。更新 ConfigMap 对应的 values 会触发滚动更新。更新通过 subPath 加载的运行 Secret 后，执行 `kubectl -n dev-base rollout restart deploy/base-<服务>`。
- `services.<服务>.secretMounts` 接受“目录名 → Secret 名”的映射，挂载在 `/run/<目录名>`。`env` 支持原生 Kubernetes env 列表。user、tenant 和两个 IAM 需要在各自运行 Secret 中提供 `fields.json`，user 和 IAM 还需要 `password.pem`。
- 部分服务在启动时检查审计事件的归属。按该环境实际的归属填写服务配置的 `extra.auditProducer.unscopedTenant`；Safe 和 Notify 的 `extra.project` 默认取环境标识。首次启动 Temporal Worker 之前，在目标 Temporal 创建 `shared.temporalNamespace` 对应的命名空间，并核对保留期。
- S3 公共配置填写 `shared.objectStore.endpoint`、`region`、`bucket`、`dir` 和 `publicDir`。共享桶示例分别使用 `tenants` 和 `public` 作为受管根和公开目录。浏览器需要能访问签发的外部地址。内网地址使用 `internalEndpoint`，按桶配置 `internalEndpointPathStyle`。授权临时 PUT、预览和正式读取所需的跨域请求头，限制来源站点。按[运行手册](../../../backend/base/static/STORAGE_USAGE.md)配置列举权限和临时清理。仅品牌图片按精确业务路径开放匿名 GET，禁止整桶、整个公开目录及临时目录匿名访问。可参考 [MinIO 初始化策略](../../docker/paas/compose.yaml)。仅对支持该动作的平台新桶，由桶所有者合入[7 天未完成分片规则](../../docker/storage-policy.md#支持分片生命周期动作的-s3-新桶)并回读确认。存量桶只核对。
- 开启设备录像导出时，参考 [示例配置](../examples/base-values.yaml) 为 Artifact 追加 `video_compose` 和 `base-device` 的独立策略，保留其他业务使用的种子。为私有桶的 `video-compose/` 前缀设置两天过期。内网 S3 需将设备服务的 `extra.artifactOrigin` 设置为实际签名链接的来源，虚拟主机模式要包含桶名。发布顺序与复验见[录像合成](../../../backend/base/artifact/docs/design.md)。
- Artifact 从运行 Secret 的 `artifact-s3` 文件读取凭据，Static 从 `extra.storage.platform` 获取独立凭据。业务服务通过 `base-static:10004` 签发和确认，平台 IAM 与业务 IAM 都用 `base-iam` 作为服务身份。跨命名空间的调用方按 `catalog.yaml` 的 `storageClients` 和工作负载标签放行。建议内网启用双向 TLS 校验工作负载身份。以 `shared.storagePrefixes` 补充部署专属存储前缀，避免匹配其他业务域名。
- Static 核对平台容量还需 `base-subscription:10011`。使用外部订阅服务时设置 `subscriptionAddress`。停用有效期中间件不会免除容量校验。对象存储、处理器、调用授权和 OpenIM 配置见相应服务的 `backend/base/<服务>/configs` 和 README。
- 启用 NetworkPolicy 执行的集群中，除上述订阅核验、订阅商业入口、成员站、知识和交易服务规则外，默认仅同一命名空间可以访问内网 gRPC。其他受信工作负载需要访问时，通过该服务的 `extraIngress` 增加 Kubernetes NetworkPolicy 规则，限定来源和端口。共享的生产者身份和凭据要按环境分别发放。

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
