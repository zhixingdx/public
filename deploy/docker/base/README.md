# 本地 Docker 部署

后端默认从 `registry.cn-gdgz1.ctyun.cn/zhixingdx` 拉取 `linux/amd64` 的 `dev` 镜像。Apple Silicon 需要 Docker 的 amd64 模拟支持。每次启动检查所选后端的最新标签，已存在的镜像层由 Docker 复用。本机密钥、数据库、平台 IAM 与租户 IAM 由 OIPivot 独立初始化。

`deploy/docker/base` 编排后端和工作台，引用 `deploy/docker/paas` 的基础组件。两套 IAM 运行同一 base-iam 镜像，分开保存员工库和凭据密钥，共用按租户隔离的 base-safe。平台管理请求由 `platform-base-iam` 核验平台租户 `1000` 的员工。租户员工可直接登录 `base-iam`，也可先用 `base-user` 通行证关联单位。员工通常访问 base Portal 和 shared Manage，成员通过 `shared-member` 登录后访问 shared Portal。实际启用的端和依赖以服务配置为准。

旧部署升级前，在旧目录使用原 Compose 项目执行 `docker compose --env-file .env.local down` 保留卷。首次初始化会把旧目录下的配置及密钥移到新目录，并在本机环境文件中保留旧项目名以复用命名卷。从旧版专用 safe 切换到共享 safe 时，普通租户的旧会话和邀请需要重新登录或签发。仅迁移部署目录时会沿用原有会话存储。新安装默认项目名为 `oipivot-base`。

业务方可使用[无源码部署包与备份工具](../README.md)。有已存在的项目卷时，启动入口先检查本地密钥的完整性。关键材料丢失需从同一备份恢复。

## 按需启动

安装 Docker Compose v2.24.4 或以上版本、Python 3、OpenSSL 和 mkcert。运行单个后端只需要后端及其依赖。首次启动 HTTPS 工作台时安装本地证书，填写种子管理员手机号。平台门户静态文件由 web-platform 镜像提供。飞书登录可按需配置。

```sh
deploy/docker/base/start.sh base-notify
deploy/docker/base/start.sh base-model shared-ai shared-facility
deploy/docker/base/start.sh base-knowledge base-analysis
deploy/docker/base/start.sh
deploy/docker/base/start.sh all
```

| 入口 | 启动范围 |
| --- | --- |
| 指定 `base-*`、`shared-*` 或 `platform-base-iam` | 所选服务与 Compose 声明的依赖 |
| 无参数 | 平台管理门户、audit、safe、user、tenant、iam、dataset、static、artifact、subscription（精简模式除外） |
| `all` | 工作台及已加入扩展组的后端。执行 `docker compose --env-file deploy/docker/base/.env.local -f deploy/docker/base/compose.yaml --profile extended config --no-env-resolution --services` 查看本项目清单。购物车默认关闭 |

`deploy/docker/base/.env.local` 可设置 `OIPIVOT_TAG`、`OIPIVOT_REGISTRY` 和 `PLATFORM_PORT`。使用与目标镜像版本对应的仓库配置和迁移。单个服务的 release 标签仅对该服务有效。开发机只向回环地址发布工作台端口，其他服务可从同一 Compose 网络按服务名及各自 README 中的端口访问。管理和租户 HTTP 接口需要对应的 IAM，在单服务联调时按需同时启动工作台或通过 `deploy/docker/tenant-web/start.sh [--extended | all | base-* | shared-* ...]` 一并拉起租户宿主。

本机首次启动 `shared-elearning` 时需要同版 `base-stat` 镜像。新环境用独立的 `engagement-redis`，只在测试策略下自动注册并激活 `shared-elearning / lesson-watch`，仅计员工和成员的有效观看。启动中断可重跑同一命令。人工排空的路由须按统计控制面状态处理，启动脚本不会将其重新激活。测试策略不可用于生产。在 shared-approval 中核对 `shared-elearning:coursePublish` 流程，并给独立审核员分配 `r:course-publish-approver` 或适用的全局审批角色。

`APPROVAL_PROCESS_OWNER` 指定官方审批模板的建立单位，默认使用业务官方单位 `10000`。工作室、课程和项目从办理租户的本地已发布引用解析审批。工作室行业元数据空间由 `STUDIO_METADATA_SPACE` 指定，默认留空。工作室按来源登记私有资料，知识服务通过受控取件接口核对原件。联调前核对 `shared-studio:profilePublish` 流程，为独立审核员分配 `r:studio-publish-approver`。

### 生成模型和工作室问答

本机同时启动 `base-model` 和 `shared-ai`。按[模型服务配置顺序](../../../backend/base/model/README.md#配置与开放顺序)登记受信端点与凭据范围，发布并启用连接、模型、部署与点价，核对消费单位的可用范围和点数。Compose 为 `shared-ai` 到 `base-model:10021`、模型服务到 `base-subscription:15011` 分别挂载双向 TLS 材料。单位管理员可在模型配置页按用途预览并发布路由。发布 Agent 版本时选择允许来源，可按用途路由或指定部署版本。

首次部署为 AI 运行记录生成独立的 `.local/extended/shared-ai/fields.json`，只读挂载到 `extra.runFieldKeyFile` 指向的 `/run/secrets/ai-run-fields.json`。密钥与运行库一起备份，丢失时停止启动，禁止用新密钥覆盖。验收使用空库和独立目录。计费调用需在 `.local/extended/shared-ai/config.yaml` 的 `extra.runBudget.maxMicros` 中显式设置整轮微点上限。缺省为 0，仅允许平台试用、自配和零价调用。

工作室问答只允许显式批准的平台部署。先在 `.local/extended/shared-ai/config.yaml` 的 `extra.boundCallers` 和 `.local/extended/knowledge/config.yaml` 的 `extra.runtimeCallers` 中核对 `shared-studio` 授权。在 `shared-ai` 的 `extra.studioDeploymentVersions` 列出获批的**部署版本 ID**。将 Agent 的 `deploymentVersionID` 指向其中一个版本，`allowedSources` 仅选择 `PLATFORM`，发布并启用后再绑定到工作室。用已获权资料验证 [shared-studio / askStudio](../../../backend/shared/ai/internal/biz/bound.go)。更换部署版本时同步核对名单和 Agent 版本。

扩展部署在 `.local/knowledge-tls` 为知识、工作流、AI 和工作室分别生成证书，容器仅挂载自己的目录。AI 和工作室经双向 TLS 访问 `base-knowledge:10013`。知识服务按需调用 `shared-studio:10208` 取件，通过 `base-workflow:14010` 解析和启动 `platform/knowledge-index`。工作流原有普通及审批监听保持独立。

知识库以新环境、新库和同版镜像验收，可先用[独立卷试验](#独立卷试验)。启动脚本不会迁移旧库或自动改写已有的工作室接入配置。需要复用工作台时，先备份现有配置和数据，保留原卷，逐项核对以下内容。

1. 在 `.local/extended/shared-studio/config.yaml` 手工检查并移除旧的 `extra.indexBucketURL`。新版严格解码会拒绝该字段。保留现有数据库、密钥、审计和审批配置。
2. 确认独立的 `knowledge` 库和用户、`.local/extended/knowledge/config.yaml`、四个服务各自的证书目录已就绪。知识服务通过 `base-static` 访问私有原件，无需对象存储管理员凭据。对照当前 Compose 文件核对生效挂载，避免旧覆盖文件继续传入存储密钥或旧服务地址。
3. 核对单位订阅、员工权限和来源授权。更新相关容器后检查工作室与知识库列表，再以无敏感内容的样本验证上传、来源取件和越权拒绝。工作室向 AI 提交资料的 10105 端口仅用于受信任的隔离网络，不发布到宿主。

工作室私有取件另需在知识服务的 `extra.studioOrigins` 登记签名下载地址的源（协议、域名及端口），不包含对象路径和签名。若使用私有对象存储，为工作室和知识服务分别按域名配置 `extra.privateTargets` 的实际专属地址和信任根公钥。未登记的地址默认拒绝访问。

恢复已删除资料前，还要为 `base-knowledge` 单独授予[审计正文回读](../../../backend/base/audit/README.md#部署配置)。受信内网模式下，将以下片段合并进 `base-audit` 的 `.local/audit/config.local.yaml`，保留已有的生产者配置。示例地址须替换为审计服务实际看到的知识服务专属静态来源 IP，多个副本逐个配置 `/32`。禁止使用整个容器网段、共享代理或宿主 NAT 地址。地址不固定时使用双向 TLS，回读默认关闭。

```yaml
extra:
  producer:
    trustedPayloadReaders:
      base-knowledge: ["192.0.2.14/32"]
```

重新加载审计配置后，用独立测试库验证删除与恢复，并核对其他服务身份读取相同记录被拒绝。生产环境推荐按[证书身份](../../../backend/base/audit/configs/examples/zz-deployment.yaml.example)授权，不能同时配置 IP 白名单。

扩展服务的覆盖配置位于 `.local/extended/<服务>/config.yaml`（`base-*` 使用短名如 `device`，`shared-*` 使用部署名如 `shared-ai`）。各数据库账号和微信字段密钥首次随机生成并保留。`base-device` 仅开放内网 gRPC（`:10020`）并默认允许 `shared-facility` 调用，租户终端台账与在线统计经由 `shared-facility`（员工与设备均使用 Manage `:11113`）提供。CRDT 默认沿用文档归属服务名 `shared-resource:10108`，同时放行平台与租户本机来源。RTC 音视频、OpenIM、微信、短信、设备云、支付渠道、模型推理、向量检索及统计查询源，按对应功能填写自己的服务地址与授权。媒体处理任务还需在 Artifact 登记处理器及限于 `base-analysis` 前缀的调用策略。编辑后从相同入口重新启动，必要时执行 `docker compose restart <服务>` 以重新加载配置。

租户 IAM 等待 Temporal 健康，加载 [tenant-iam.yaml](tenant-iam.yaml) 中的 `default` namespace。平台 IAM 由初始化脚本设置 `extra.disable_join_openings: true`，不挂此文件。首次切换、异常排查和回退见 [IAM 部署](../../../backend/base/iam/README.md#部署)。

启用删除归档的服务（含两套 IAM）等待 Temporal 健康，PaaS 试用环境还等待命名空间初始化完成。Compose 统一注入 `OIPIVOT_AUDIT_TEMPORAL_ADDRESS=temporal:7233` 和 `OIPIVOT_AUDIT_TEMPORAL_NAMESPACE=default`。升级时用原来的启动入口重新创建受影响容器，单独执行 `restart` 无法加载新增环境变量。无需改动已有 `.local` 配置。按[审计确认补投](../../k8s/README.md#审计确认补投)核对计划与队列。

业务 IAM 通过 `.local/tenant-identity/iam/config.local.yaml` 的 `extra.initTenants.data` 初始化官方单位 `10000`（`kind=official`、`realm=default`），与平台租户 `1000` 分开。首次初始化可通过环境变量 `OIPIVOT_OFFICIAL_ADMIN_PHONE` 指定管理员手机号，未设置时使用 `.local/iam/login.local.yaml` 中已配置的管理员手机号，口令独立生成。再次运行保留已有种子。已有本机部署重新运行初始化并重启 `base-iam` 后生效。使用自定义 YAML 或外部租户种子时请在对应来源维护官方单位。

所有租户都可由具备 `SetTemplateVisibility` 权限的员工共享本单位任务模板。升级 `shared-task` 前，从实际挂载的任务配置（默认 `.local/extended/shared-task/config.yaml`）删除 `extra.officialTenantID`。初始化会保留已有配置，新镜像遇到旧键会拒绝启动。保留成员开关、流程授权和数据库连接，更新镜像与配置后重建任务容器。业务 IAM 的官方单位、审批和 AI 服务的配置不受影响。

新建平台租户的时区默认为 `Asia/Shanghai`。升级现有部署时，检查 `.local/iam/login.local.yaml` 的 `extra.initTenants.data[].timezone` 是否已填写该单位的 IANA 时区。

`shared-ai` 的外部 HTTP 请求默认只允许公网目标。需要访问私有服务时，在 `.local/extended/shared-ai/config.yaml` 的 `extra.privateTargets` 中，以该服务的完整域名为键、允许的私网 CIDR 列表为值。旧版生成的 `{"object-store": ["9000"]}` 需删除或替换为实际部署值。

## 员工与成员日历

新环境初始化时，成员服务允许 `shared-calendar` 按已知 ID 核验成员。旧环境会保留已有配置。启用日历前检查实际挂载的成员配置（默认 `.local/extended/shared-member/config.yaml`），向 `extra.allowedMemberValidationCallers` 追加 `shared-calendar`，保留原列表。无须为日历添加 `allowedMemberIDCallers` 或 `allowedUnmaskCallers`。更新后重建成员容器，核对日历能访问同环境的成员、单位、IAM 和审计服务。

员工经租户网关访问 11109，成员经成员网关访问 12109。旧镜像曾用 12109 承接员工流量，升级时同步切换日历镜像和两端网关。登记菜单后再按[员工日历授权](../../../frontend/project/tenant-web/README.md#我的日历与单位排程)开通单位与员工角色。

## 商品目录

在仓库根运行 `deploy/docker/tenant-web/start.sh shared-catalog`。[Compose](compose.yaml) 启动 IAM、租户、成员、存储和审计依赖，挂载目录的本地配置和存储配置。使用独立空库及同版镜像、菜单和前端，按[目录部署说明](../../../backend/shared/catalog/README.md#部署和恢复)核对十七张表及索引。

1. 获权员工进入 `/t/tw-local-east/admin/catalog` 开店。新店默认停用，创建者获得本店的启停、选品、上架、定价、陈列和网点关联权限。授权管理员在「店铺授权」分配本店动作，员工另需相应 IAM 权限。开店不会授予租户主档、销方绑定、交易或财务权限。办理销售、复核、收款配置或店铺财务时须给租户和对应员工角色授予 `shared-catalog-scope-read` 供员工自查，无需开通商品目录页面。换绑后如需继续处理旧单，请按[原绑定期授权](../../../backend/shared/catalog/README.md#换绑后的原单权限)逐项指定。
2. 由租户核准销售主体，具有本店绑定权限的员工将店铺绑定到该主体，再启用店铺。主档人员建立并启用分类、保存草稿和发布。店员按整款预览并确认选版，再逐个规格配置受众、价格和上下架。实物还需建立可用自提网点、关联本店并在选版时选择网点。当前实物仅可展示与目录核价。
3. 另一单位员工从 `/t/tw-local-west/workspace/catalog?sellerTenantID=tw-local-east&shopID=店铺编号` 选购。成员登录[本站](../../../frontend/project/member-web/README.md)后使用 `/zh/member/catalog?shopID=店铺编号`。更新网关模板后重建相应 Web 容器。两端仅代理各自的 HTTP 路径。本地目录的 10116 强制双向证书，客户端须使用各自的工作负载身份。带证书的内部核价见[隔离验收](../../../docker/acceptance/catalog/README.md)。

## 营销优惠

服务与开卖分别控制。`OIPIVOT_PROMOTION_PROFILE` 留空时不随扩展组启动。启用此组会叠加 `compose.promotion.yaml`，向交易提供 10121 地址和独立只读挂载的 `promotion-trade-tls`。启用营销的门店必须持续核价。人工服务的接单前取消已接通，自提和接单后完整销退验收前仅用于隔离联调。

1. 按[账号删除和恢复确认](../../../backend/base/audit/README.md#账号删除和恢复确认)登记本项目成员归档来源。为 `shared-promotion` 单独签发只允许读账号状态的凭据。在 `python3 init-local.py --print-dir` 所示目录下将客户端证书、私钥、服务端根分别放到 `promotion-account-tls/{cert.pem,key.pem,ca.pem}`。不要与购物车共用身份。
2. 在 `.env.local` 设置 `OIPIVOT_PROMOTION_ACCOUNTS_ADDR` 指向对应强验证入口，并设置 `OIPIVOT_PROMOTION_PROFILE=extended`。重新初始化扩展服务。检查目录信任新增的 `commerce-tls/promotion-client-tls`。独立的 `promotion-server-tls` 用于内网 10121，`promotion-trade-tls` 供交易调用方验收，禁止暴露到浏览器。
3. 核对本机 Temporal 的 `default` 命名空间、[到期任务与预算流水](../../../backend/shared/promotion/README.md)、门店营销权和管理台各自的动作授权。只有隔离测试可在 `extended/shared-promotion/config.yaml` 的 `extra` 配置 `enableSales: true`。员工 Manage 11121 与成员 Portal 12121 分开，本站领券入口由成员宿主 `extensions.promotionEnabled` 控制。
4. 暂停新发券前置 `extra.disabledWrites: true`，保留券包、原单收尾、账号查证和到期任务。关闭菜单或关停服务不能撤销门店已有承诺。

## 购物车

目录直购和订阅采购都可独立运行。`OIPIVOT_CART_PROFILE` 留空时，`all`、`--extended` 和单独启动交易均不拉起购物车。启用前须完成以下核对。

1. 拿到本项目的[账号归档核验入口](../../../backend/base/audit/README.md#账号删除和恢复确认)。该入口必须读取本项目实际账号删除确认、恢复记录所在的同一主库。逐租户确认 `base-iam`、`shared-member` 的证书、部署名和历史来源齐全。写入必须受控，禁止未验证调用方的内网写入口并行写同一库。为购物车客户端在 `extra.producer.identities` 绑定真实租户、`shared-cart` 和实际部署名，设置 `readAccountState: true`、`readPayload: false`。普通本机 `base-audit` 用于常规审计，不能给它另挂读证书就把普通内网写入作为可信的账号注销依据。没有上述独立权威入口时保持关闭。
2. 先按默认模式完成本机初始化。在 `python3 init-local.py --print-dir` 返回目录下新建 `cart-account-tls`。将部署方签发的专用客户端证书、私钥和账号服务端签发根分别存为 `cert.pem`、`key.pem`、`ca.pem`。只读挂入购物车容器，服务端证书须匹配 `base-audit`。不要复用目录凭据。保持顶层 `OIPIVOT_PROJECT` 与账号审计项目一致。
3. 在 `.env.local` 设置 `OIPIVOT_CART_PROFILE=extended`、`OIPIVOT_CART_ACCOUNTS_ADDR=账号核验内网主机:端口`，替换为可从容器访问的实际地址。使用 `TENANT_VALIDITY_MODE=local` 或 `header`。运行 `python3 init-local.py --print-dir` 会准备 `extended/shared-cart` 的独立 MySQL 库配置、操作签名密钥和 `commerce-tls/cart-client-tls`。目录在原有信任清单中追加该客户端的公开根，客户端验证 `shared-catalog`。已运行的目录和订阅服务须重新加载信任与租期调用方清单。沿用本项目的叠加文件重建这两个容器后，执行 `./start.sh shared-cart`。Redis 用于限频。
4. 购物车内网 `shared-cart:10120` 强制双向认证。初始化单独签发 `cart-server-tls`（服务端 DNS `shared-cart`）和 `cart-trade-tls`（客户端 URI `spiffe://oipivot.local/service/shared-trade`）。购物车只读挂载前者到 `/cart-server`，通过 `server.grpc.mtls` 使用 `cert.pem`、`key.pem` 和 `ca.pem`。开启购物车后 `compose.cart.yaml` 将后者只读挂载至交易的 `/cart-client`，同时配置 10120 和固定证书名。人工服务整行结算须一并重建交易、员工工作台和成员 Web。订阅购买仍走专用入口。缺少签发材料时须核对原文件，不要替换其他服务证书。
5. 仅向已核验的 `shared-trade` 开放 `ResolveSelection`、`HoldSelection`、`GetSelectionHold`、`ConsumeSelection` 和 `ReleaseSelection`。无需启动交易即可单独使用购物车。10120 不映射到宿主机，不接入 HTTP 网关。网关仅放行员工 Manage 11120 和成员 Portal 12120 各自的本人查询与修改 POST。为员工分别授权查询和修改。检查两个入口均能按原租户查证账号状态，模拟权威入口不可用时应拒绝处理，直购不受影响。

6. 初始化会为购物车配置本机 Temporal 的 `default` 命名空间。核对[账号清理计划与消费者](../../../backend/shared/cart/README.md#账号清理与运行核对)，缺失或冲突时先排查队列、项目与归档连接。停用前暂停本项目计划，启用后手动恢复已暂停计划。

暂停修改时在私有 `extended/shared-cart/config.yaml` 合并 `extra.disabledWrites: true` 并重启购物车。完全关闭前先核实所有暂留已有消费或释放终决，停止 `shared-cart` 容器，再清空上述两个购物车变量并重新运行初始化。重新加载目录后不再信任该客户端。保留原库、操作密钥、证书和账号归档记录，恢复时按同一项目与同一来源核对。

## 库存管理

在仓库根执行 `deploy/docker/tenant-web/start.sh shared-inventory`。使用同一项目的租户、IAM、审计、目录、Static 和库存镜像。库存通过 `base-static:10004` 签发及确认凭证，不单独保存存储密钥。浏览器上传和预览需可达外网 HTTPS 地址，库存容器需能访问对象内网下载地址。已部署过订阅服务的环境，先确认其生效的[期限核验清单](tenant-validity/subscription.yaml)包含 `shared-inventory`。更新清单后须让订阅服务重新加载。遗漏时库存操作会返回 `SUBSCRIPTION_UNAVAILABLE`。

初始化会保留原有交易和支付证书，在 `commerce-tls/inventory-client-tls` 单独签发库存客户端，目录使用 `catalog-server-tls/clients.pem` 合并信任。首次启用时确认目录已按新版主 Compose 重建，支付不会信任额外签发方。员工网关只向 `shared-inventory:11119` 转发员工操作。库存内网 10119 独立启用双向认证，不向宿主或网关发布。`inventory-server-tls` 仅挂到库存服务，使用 `clients.pem` 同时验证交易及履约客户端。首次使用发运功能前重新运行初始化并重建库存，保留已有交易证书。交易使用 `inventory-trade-tls`，履约使用 `inventory-fulfillment-tls` 和其中的 `inventory-ca.pem` 核验库存服务端。各目录均不包含 CA 私钥。此处只准备服务端和调用条件，交易下单和实际派发由对应的调用方另行接入。

单人调账默认关闭。确需开通时，在 `OIPIVOT_LOCAL_DIR` 指向的 `extended/shared-inventory/config.yaml` 中合并 `extra.singleOwnerAdjustment`，按库存品基础单位同时填写 `perEventLimit` 和 `dailyLimit` 两个正整数，单次不高于当日，当日不超过一万亿。重建库存并核对各副本一致。平台上限不赋予员工权限，租户仍须设置库点与库存品政策。关闭时删除整个配置项，勿填零值。

员工在 `/t/tw-local-east/admin/inventory` 新建库存品。库存品选择还需开通 `shared-inventory-items` 菜单对应的查询动作。启用店铺、销方和自提网点后，在店铺授权授予 `stockBind`。开空仓不会自动授予库内权限。授权管理员明确授予查看、配置、供货、收货和质检，换库时需要原库和新库两边的供货权。配置员工先看影响再改安全库存。顾客退回由履约通过原有内网证书登记，实收先进隔离。员工在管理台按原库点权限查看和检验退回，凭证通过原有私有存储入口上传和预览。营业员只需库存摘要入口及对应店点的 `stockRead`，看不到其他店点和库内余额。停用和恢复见[库存验收](../../../docker/acceptance/inventory/README.md)。

## 租户财务

在主 Compose 中启用扩展组。先按本机初始化流程准备 `shared-finance` 独立数据库、审计身份、订阅有效期校验、私有存储和 Temporal。财务服务只向员工管理台开放 11124 端口下的 35 个 POST 路由。更新管理台菜单和代理配置后，再按[员工分工](../../../backend/shared/finance/README.md#员工管理台)授权。交易财务和租户财务分别设置权限。

初始化为五个上游分别生成或补全客户端和服务端信任链。目录和支付分别挂载 `commerce-tls/finance-client-tls`、`commerce-tls/payment-finance-tls`，交易、履约和发票分别挂载 `trade-finance-tls`、`fulfillment-finance-tls`、`invoice-finance-tls`。客户端只挂自己的目录。上游服务端的 `clients.pem` 包含允许的调用方信任根。只更新证书文件不会让运行中的连接重新握手，启用前重建受影响的本机容器并复核受信调用和拒绝用例。

取数默认关闭。在 `.local/extended/` 对应服务的私有配置中按[上游授权清单](../../../backend/shared/finance/README.md#运行与恢复)分别配置。销售、采购与订阅均按接收方租户授权。未开放的来源须显示缺资料或待核。密钥和银行原件不能提交到仓库。

## 订单与交易

成员交易需先完成[账号来源登记](../../../backend/base/audit/README.md#账号删除和恢复确认)。在 `.local/extended/shared-trade/config.yaml` 设 `services.base-audit-accounts` 指向独立的双向认证入口。在仅交易挂载的 `.local/commerce-tls/trade-client-tls/` 下另放专用账号证书、私钥和签发根，`extra.accountTLS` 的 `certFile`、`keyFile`、`caFile` 分别指向 `/trade/account.crt`、`/trade/account.key`、`/trade/account-ca.crt`，并设 `serverNames.base-audit=base-audit`。不复用目录或普通审计凭据。只有员工采购或官方订阅时可不配。

扩展组的[售后](../../../backend/shared/aftersale/README.md)使用独立库、Temporal 和审计配置。初始化时分别签发 `trade-server-tls` 与 `trade-aftersale-tls`，售后仅以自己的服务身份访问 `shared-trade:10117`。在网关按清单分别开放员工 11122 和本站成员 12122 的 POST 操作，成员站身份与交易一致。经营端授权随交易菜单下发，采购与订阅分别核权。

扩展组的[发票](../../../backend/shared/invoice/README.md)独立建库，依赖交易、目录、私有存储、成员、租户授权、Redis、审计和 Temporal。初始化为发票签发单独的 `trade-invoice-tls` 与 `commerce-tls/invoice-client-tls`。容器仅挂载自己的客户端证书。员工使用 Manage 11123，单站成员使用 Portal 12123，10123 仅探测。先配置销方员工的店铺开票经营授权、菜单操作和主体岗位，再核实销售主体与原分类税目。发票入口随交易订单页面挂载，不能通过店铺开关替代分工。

交易与履约各使用独立数据库。主 Compose 为支付启用 gRPC 双向 TLS，单独初始化支付时只需 `commerce-tls/payment-server-tls`，无需目录证书。按[部署示例](../../../backend/base/payment/configs/examples/zz-deployment.yaml.example)填写业务来源、租户、动作、付款人类型和直联渠道，客户端身份及签发根须与授权一致。付款指令只通过内网 10023 进入，平台和租户员工分别走 11023 和 12023。

启用电商时，交易凭自己的证书向目录核验销方、经营期和店权，再向支付提交资金操作。交易到履约使用单独证书。支付不访问目录。官方订阅购买还需在 Compose 的 `-f compose.yaml` 后追加 `-f compose.trade.yaml`，并保留原宿主需要的其他配置。

**可选的官方店订阅购买。** 先取得实际店铺 ID，在 `.env.local` 设置 `OIPIVOT_SUBSCRIPTION_PURCHASE=true`，保留 `TENANT_VALIDITY_MODE=local` 或 `header`。精简部署没有订阅服务，启动脚本拒绝同时开启。执行 `python3 init-local.py --print-dir` 后，在返回目录的 `extended/subscription/config.yaml` 合并以下字段，保留数据库和审计配置。示例 ID 换成实际官方单位和店铺。

```json
{"extra":{"commerce":{"shops":[{"realm":"default","sellerTenantID":"10000","shopID":"shop001"}]}}}
```

执行 `./start.sh shared-trade`。开关为真时启动脚本自动叠加 `compose.trade.yaml`，项目内网使用 `base-subscription:13011`，不向宿主机发布该端口。直接调用 Compose 时仍须显式追加该叠加文件和 `--env-file .env.local`。默认关闭时不注册订阅购买服务。手动联调普通交易与精简部署时应将 `compose.lite.yaml` 放在 `compose.trade.yaml` 后，确保精简模式移除订阅服务。

初始化生成 `subscription-server-tls` 和 `subscription-{catalog,trade,fulfillment}-tls`，每个容器只读自己的叶证书和同组 CA 公钥。生成过程不持久化 CA 私钥，材料缺失时拒绝部分重签。不同环境必须独立签发，禁止将本机材料复制到集群。订阅仅登记店铺准入，仍需在线授权员工并为店铺绑定已核准的收款商户。停卖时先关闭套餐销售或移除店铺登记，核对待付、待交付和退款中的原单后再关闭整条商业链路。

目录、履约和交易使用各自的通信凭据。`commerce-tls/fulfillment-client-tls` 单独签发履约查询目录的客户端身份。目录沿用 `/catalog/clients.pem`，按调用方信任交易、库存和履约的公开根。更换该文件后应重启目录使信任生效。履约证书只允许核验该员工当前获授的履约动作，不可查库存映射或核价。

启动 `shared-trade` 会带上 `shared-fulfillment`。履约依赖 MySQL、审计、目录、租户和动态 IAM。[Compose](compose.yaml) 通过 `fulfillment-client` 向交易注入 `extra.fulfillmentTLS`，通过 `fulfillment-server` 向履约注入 `server.grpc.mtls`。10118 默认只接受经证书核实的 `shared-trade`，信任文件为 `/fulfillment/clients.pem`。入站密钥挂载在 `/fulfillment`，访问目录 10116 的独立客户端密钥挂载在 `/catalog-client`。不同角色不得共用私钥。

**履约财务取数**　在本目录使用 `python3 -c 'from pathlib import Path; from workflow_tls import prepare_fulfillment_tls; prepare_fulfillment_tls(Path(".local"), finance=True)'` 可为隔离联验签发独立的财务身份，自定义本机目录时替换 `.local`。只将 `fulfillment-finance-tls` 的证书、私钥与 `fulfillment-ca.pem` 只读挂给财务消费者。履约端仍只挂载原服务端目录，`clients.pem` 合并两个公开签发根，不更换交易证书。按[授权配置](../../../backend/shared/fulfillment/README.md#财务只读取数)在本机私有 `extended/shared-fulfillment/config.yaml` 设置 `extra.financeReader`，重启履约后验证。撤权时移除该配置并重启，核对旧证书不能再取数。交易与员工网关不获财务访问权。

**人工履约工作台**　工作台监听内网 11118，网关只转发履约 Manage 的 `work`、`pickup` 和 `return` 已列明 POST。员工以 IAM 会话和目录对原单店铺、销方绑定的独立授权办理。履约只处理原单，不接入 10011 租户期限校验。交易 HTTP 仍沿用统一配置。首次销售人工服务前，须先在交易配置店铺接单和服务时限。如需按次销售，在交易的独立配置中显式设置 `extra.perUnitService: true`。

在 `.env.local` 设置 `OIPIVOT_PICKUP_FULFILLMENT=true` 并运行 `./start.sh shared-fulfillment`，脚本会叠加 [compose.pickup.yaml](compose.pickup.yaml)，启动库存并将 `inventory-fulfillment-tls` 只读挂载至履约的 `/stock-client`。履约使用专用身份访问 `shared-inventory:10119`，由 `inventory-ca.pem` 核实库存服务端。默认关闭时不挂此凭据，也不因启动履约而拉起库存。该开关只启用自提履约。关停前先停止新派单，核清出库待办、封闭、交接与现场差异，再移除客户端及授权。

切换同版交易、目录、履约和两端宿主。停用前停止新派单，核清未完成批次、待同步命令和冻结后备份全部履约表。详见[仓外双副本验收](../../../docker/acceptance/fulfillment/README.md)。

解压部署包后先在独立项目运行 `python3 init-local.py --print-dir`，确认目录、支付、履约各自的服务端证书，以及交易的目录支付、履约以及已启用的购物车、营销客户端证书均已生成。包内提供 `compose.trade.yaml` 和 `trade-server.yaml`，不含本机凭据。首次启用独立履约时停止旧交易服务及 Worker，使用空的交易库和履约库，禁止新旧写入方并存。配置初始化只补齐部署材料，不负责旧库迁移。

先登记店铺、授权并绑定已核准的销售主体。平台按[支付配置](../../../backend/base/payment/README.md#平台直联与店铺收款)为该 `sellerPartyID` 配置直联渠道或核准签约商户。店铺员工按支付方式选择商户并启用收款，筹备店可提前配置，开售前须启用店铺。商户总账另行授权，店铺财务权限不能代替总账授权。目录管上架，交易的经营开关另行初始化为停卖，核对商户后才开售。用 `make verify SERVICE=shared-fulfillment` 验证内网履约，用 `make verify SERVICE=shared-trade` 在隔离网络联验模拟收款和真实派单。默认 Compose 不会代为开通商户，也不注入真实支付密钥。

员工在经营单位进入 `/t/tw-local-east/admin/trade?shopID=店铺编号` 处理订单，采购员工从工作台的「我的订单」「单位采购」查看订单。本站成员使用 `/zh/member/trade`。切换经营单位或成员身份后重新核验，严禁用不同员工的付款码替换原单。

## 项目协作

新环境在本地初始化时生成 `.local/extended/shared-project/config.yaml` 和独立数据库账号。员工通过租户网关访问 11115，成员通过本站网关访问 12115。10115 供内网探测和 AI 对项目原单的核验。启动项目前先升级任务服务，确保识别项目来源。以下命令在仓库根执行。

```sh
# 已有脚本生成的本地环境可显式补齐项目所需调用方和审批配置
OIPIVOT_ENABLE_PROJECT=1 python3 deploy/docker/base/init-local.py
deploy/docker/tenant-web/start.sh shared-project shared-task base-im shared-approval shared-comment base-model shared-ai
```

启用补齐时移除项目服务过期的 `extra.processOwner`，配置项目双向认证并移除普通 AI 端口对项目的授权。自定义 YAML 需手工合并。升级统一审批时使用独立新库，旧版审批与新版来源服务分开运行。若已启动的容器挂载旧文件，须重建该容器以读取新配置。检查 `shared-member.extra.allowedMemberValidationCallers`、`base-im.extra.notifyCallers` 含 `shared-project`，授权只用于成员有效性核验和同单位员工通知。

项目通过 `extra.aiTLS` 连接 `shared-ai:15105` 的 `extra.projectServer`，AI 通过 `extra.projectTLS` 连接 `shared-project:10115` 的 `server.grpc`。两端从 `.local/project-ai-tls/<服务名>` 分别只读挂载自己的证书、私钥和公开信任根。不要将 `shared-project` 加入普通 10105 的 `extra.boundCallers`。启用项目助手需核对单位开关、模型供给及使用权限。起草进展还须显式选择资料允许来源。使用官方 Agent 时，选择该消费单位获授权的发布版本并核对授权修订号。未启用的可选依赖从项目配置的 `services` 中移除，保留 IAM、租户、成员和审计。成员清单按任务服务 `memberTenants` 开放。

成员站按[域名网关部署说明](../../../frontend/project/member-web/README.md)挂载。启动后用 [seed-menus.sh](../tenant-web/seed-menus.sh) 核对菜单与操作登记。管理员按职责分配项目管理、工作台及具体操作权限。成员自建由单位另行开启。成果发布使用 `shared-project:releasePublish`，由办理租户引用和发布相应流程版本与表单，启用本地绑定，给独立审核员工分配 `r:project-release-approver`，核对[审批角色和流程](../../../backend/shared/approval/README.md)。

## 独立卷试验

```sh
deploy/docker/base/start.sh --paas-trial base-notify
# 如需整个工作台，先填写 deploy/docker/base/.local-paas-trial/iam/login.local.yaml
deploy/docker/base/start.sh --paas-trial all
```

试验固定使用项目 `oipivot-paas-trial`、独立的 `.local-paas-trial/` 和五个命名卷，工作台端口默认 18002，可在首次初始化前设置 `PAAS_TRIAL_PORT`。常规和试验均使用 Qiyun 的 MySQL 8.4.4、Redis 7.4.2，平台和租户身份库保持同版。如果已有卷由更高版本写入，应从原版本导出、在新卷验证导入后再切换。试验通过后，已有数据的跨主版本迁移需要单独决定和验证。停止试验并保留数据可在 `deploy/docker/base` 执行以下命令。

```sh
OIPIVOT_LOCAL_DIR="$PWD/.local-paas-trial" docker compose -p oipivot-paas-trial \
  -f compose.yaml -f paas-trial.yaml --profile extended down
```

| 组件 | 常规版本 | 新卷试验版本 |
| --- | --- | --- |
| MySQL | 8.4.4 | 8.4.4 |
| Redis | 7.4.2 | 7.4.2 |
| Hydra | v25.4.0 | v26.2.0 |
| Temporal | auto-setup 1.29.7 | server 与 admin-tools 1.32.2，分别初始化两套 SQL schema 和 default namespace |
| MinIO | RELEASE.2025-04-22T22-12-26Z | RELEASE.2025-10-15T17-29-55Z |
| OpenTelemetry Collector、nginx | 0.166.0、1.30.8 | 同常规版本 |

## 维护国内镜像

上游标签、广州路径和 amd64 manifest digest 记录在 [images.lock](../paas/images.lock)，Compose 按 digest 拉取。升级时核对官方发行版本及平台摘要，在 main 运行「同步本地部署的 PaaS 镜像」，或在已登录目标镜像仓库的机器进入平台实现仓运行 `make infra ARGS=sync-paas`。将目标仓库设为公开后，命令用匿名身份回读摘要。MySQL、Redis 直接复制 Qiyun 的 amd64 manifest，在基础 Compose 中固定。其他组件先在试验配置验证。[MySQL 发行系列](https://dev.mysql.com/doc/refman/8.4/en/mysql-releases.html) · [Temporal 容器构建](https://github.com/temporalio/docker-builds)

MinIO 社区版现提供源码。平台工具通过 Go 模块校验下载指定发布提交，编译服务端和 `mc`，镜像内附带两份许可证。维护者可以在具备 Go 和 Docker 的机器重建、推送并记录本次 digest。示例使用十月版，四月版将日期改为 `2025-04-22` 并使用相应标签。[MinIO 官方源码](https://github.com/minio/minio)

```sh
image=registry.cn-gdgz1.ctyun.cn/zhixingdx/paas-minio:RELEASE.2025-10-15T17-29-55Z
go run ./cli/oipivot infra build-minio "$image" 2025-10-15
docker push "$image"
crane digest "$image"
```

### 题库与测评

扩展服务 shared-assessment 使用独立数据库，首次生成 `.local/extended/shared-assessment/fields.json`，须与业务数据一并备份。测评四项发布分别引用对应官方模板，角色映射和版本切换由办理租户管理。`ASSESSMENT_METADATA_TENANT` 默认取 10000，示例为该租户登记 `edu.assessment` 空间的 subject、competency。启用前为独立审核员授予 `r:assessment-publish-approver`。测评面向员工与成员的端口分别是 11209 和 12209。默认关闭 AI 和行业来源，按[测评服务说明](../../../backend/shared/assessment/README.md)配置。与其他服务共用 MySQL 时，先按[并发与数据库连接预算](../../../backend/shared/assessment/README.md#并发与数据库连接预算)核对实例总量，特别是双副本部署和滚动更新期间。

## 租户有效期校验

[基础编排](compose.yaml) 默认启动 `base-subscription`，业务 HTTP 入口按代码登记和白名单执行期限校验。普通单位需由平台开通或设为免订阅，账号种子不会赠送服务。平台 IAM、Base 管理端和整个 `base-tenant` 免期限校验，继续执行原有认证与权限检查。

订阅服务依赖租户目录和审计写入。审计服务在员工 HTTP 查询时才核实期限，内部 gRPC 不校验期限。单独执行 `./start.sh base-audit` 时并列启动订阅服务，避免在 Compose 中建立双向启动依赖。

所有微服务共用顶层 `project`。在 `.env.local` 设置 `OIPIVOT_PROJECT` 即可统一覆盖默认值 `oipivot-local`，与命名容器和卷的 Compose 项目名相互独立。订阅服务的内网 gRPC 地址在 [http.yaml](tenant-validity/http.yaml) 的 `services.base-subscription` 中调整，默认 `base-subscription:10011`。在 [subscription.yaml](tenant-validity/subscription.yaml) 的 `tenantValidity.allowedIssuers` 中配置允许核实期限和申请签发的调用服务。生产环境保留双向 TLS，详见[部署和复验指南](../../../docs/tenant-subscription-duration.md#部署)。

在 `.env.local` 中统一设置 `TENANT_VALIDITY_MODE`，启动脚本和本地开发工具按此项选择编排。直接运行 Compose 时还要按下表指定文件。

| 取值 | 在 `compose.yaml` 后追加 | 行为 |
| --- | --- | --- |
| `local`（默认） | 无 | 进程内缓存，无需签名密钥 |
| `header` | [JWT 配置](compose.tenant-validity.jwt.yaml) | 通过 HTTP Header 传送凭证 |
| `disabled` | [精简配置](compose.lite.yaml) | 移除订阅及相关启动依赖，统一注入[关闭配置](tenant-validity/disabled.yaml) |

独立验收通过[公共配置写入脚本](isolated-config.sh)注入相同的关闭配置，订阅专项与完整联调保留实际校验。精简模式适用于明确不部署订阅的环境。正常模式下核验失败返回 503，不自动放行。

默认模式不挂载租户有效期密钥。每个服务进程对同一范围合并并发查询。`tenantValidity.ttlSeconds` 默认 600 秒，本地缓存自动浮动 ±10%，即每次成功核实后独立随机取 540 至 660 秒，最晚到实际订阅截止。到点后的下一次访问重新核实。实际服务截止前若提前终止或缩短服务，已缓存的有效结果仍可能生效至原缓存截止。

切换到 JWT 前，在本目录运行 [`./tenant-validity/generate-keys.sh`](tenant-validity/generate-keys.sh)。脚本在 `${OIPIVOT_LOCAL_DIR:-./.local}/tenant-validity` 新建两份 PEM 凭据，拒绝覆盖已有目录。订阅服务只读挂载 `signer.pem`，包含 Ed25519 私钥。业务服务只读挂载 `verifier.pem`，包含验签公钥。两份凭据都附有同一份独立生成的范围密钥，均需保密。双方都通过 `tenantValidity.key: file:///run/tenant-validity.pem` 读取各自的凭据。签发凭证最长 600 秒。

以下命令在本目录检查配置，成员站运行时需要额外叠加 [成员站编排](../member-web/compose.yaml)。有 PyYAML 的开发环境可运行 [`python3 test_tenant_validity.py`](test_tenant_validity.py) 验证精简、本地、JWT 三套编排，以及临时目录中的凭据隔离和防覆盖行为。

```sh
docker compose --env-file .env.local -f compose.yaml --profile extended config --quiet
TENANT_VALIDITY_MODE=disabled docker compose --env-file .env.local -f compose.yaml -f compose.lite.yaml --profile extended config --quiet
TENANT_VALIDITY_MODE=header docker compose --env-file .env.local -f compose.yaml -f compose.tenant-validity.jwt.yaml -f ../member-web/compose.yaml --profile extended config --quiet
```

切换模式时用同一组编排文件和环境变量重建相关服务与宿主，员工宿主的[启动脚本](../tenant-web/validity.sh)只修改容器内提供给浏览器的 `extensions.tenantValidity`，保留挂载的原始配置。独立渲染成员站 Nginx 模板时用 `MEMBER_TENANT_VALIDITY` 指定相同取值。浏览器回归在仓库根执行 `node docker/acceptance/subscription/tenant-validity.mjs`，JWT 模式在命令前加 `TENANT_VALIDITY_MODE=header`。回归只读现有测试资料。若刚执行过人工终止或缩短服务，请先等该入口的原结果到期。

平台「订阅方案」使用 `ListPlan` 查摘要，查看或编辑时用 `DetailPlan` 载入额度和指定渠道，按需使用 `AllRealm` 选择适用渠道。「单位订阅」通过 `ListApplicablePlans` 按目标单位筛选可授予套餐。平台角色若需要查看单户完整订阅、单条变更或单个资源包，请分别授予 `DetailTerm`、`DetailTermChange`、`DetailResourcePack`。列表操作只取摘要，授予、赠送等动作仍分开配置。

员工端需将 `BaseSubscriptionPortalPlus/ListResourcePacks` 登记在 Web 和 App 各自的服务概览读取策略下。参见[平台菜单](platform-menu.yaml)、[员工 Web](../tenant-web/menus.sql)和[移动工作台](../tenant-app/menus.sql)。登记操作不会自动为员工角色授权。
