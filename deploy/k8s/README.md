# Kubernetes 部署

每个模块各自维护 Helm Chart、默认 values 和安装入口。交付包适用于不同集群，部署者可以在自己的仓库维护 values，并用 `-f` 传给安装入口。

## 部署 Web

[Web Helm Chart](web/README.md) 支持按站点选择 Nginx 镜像或 S3 制品目录，并自动同步 APISIX 页面路由。[独立员工站](web/README.md#独立员工站)用双入口镜像和单独的域名绑定同步订阅相关接口。[独立成员站](web/README.md#独立成员站)使用成员 Web 镜像，按域名生成公开配置和同源 Portal 路由。

## 知识库与业务接入

在 Base 启用 `services.knowledge.enabled` 和清单声明的依赖。按[知识服务入站](base/README.md#知识服务入站)配置 `services.knowledge.sharedClients` 和 `sharedNamespace`，核对 [AI 入站](shared/README.md#ai-入站)、集群域名和 CNI 策略。为 `base-knowledge`、`base-workflow`、`shared-ai`、`shared-studio` 的各自服务 Secret 提供 `knowledge.crt`、`knowledge.key` 和 `knowledge-ca.crt`。私钥按服务独立保管，证书 URI 对应服务身份，服务端证书包含服务名的 DNS SAN。

`base-knowledge-runtime` 中的 `config.yaml` 需要独立的 `data.database.source` 和 16、24 或 32 字节的 `data.secret`，即便暂不接云也要提供字段加密密钥。所有副本使用同一份服务密钥并单独备份。镜像默认 `data.noCreateSchema: false`，生产环境若关闭自动建表，先用受控账号完成建表和索引检查。原件通过 `base-static` 访问，知识服务无需对象存储管理员凭据。启用跨单位官方库时，在知识服务和 AI 的 `extra.officialTenantID` 指定相同的实际官方单位。知识服务留空时不引入其他单位的官方库。

AI 和工作室使用双向 TLS 连接 `base-knowledge:10013`，知识服务回调 `shared-studio:10208` 获取获准的原件。在知识服务的 `extra.studioOrigins` 登记签名下载地址的源，私网对象存储需要为两端分别配置按域名限定的 `extra.privateTargets` 和信任根公钥。工作流为知识服务独立开放 `14010`，只允许解析定义和启动实例。知识配置可通过 `services.knowledge.config.services.base-workflow` 覆盖该专用地址。按实际租户配置订阅授权和工作室模型白名单，默认不允许工作室向普通模型发送业务资料。

资料恢复需要 `base-audit` 对独立知识服务身份开放归档正文回读。生产环境建议启用审计双向 TLS，在 `services.audit.config.extra.producer.identities` 下按[客户端证书 URI](../../backend/base/audit/configs/examples/zz-deployment.yaml.example)绑定实际租户、`service: base-knowledge`、来源部署 ID 和 `readPayload: true`，并为知识服务的审计客户端配套证书。证书模式禁止同时配置 `trustedPayloadReaders`。仅在受信内网且来源固定时，才可在 `services.audit.config.extra.producer.trustedPayloadReaders.base-knowledge` 中逐个登记专属来源 IP 的 `/32` 地址。不得以整个集群网段、共享网关或 NAT 地址放行。未授权时无法恢复归档正文。

## 订阅购买部署检查

1. 先核对各服务目标版本的数据库结构。Shared 交易相关服务保留 `data.noCreateSchema: true`，建表与变更使用独立受控账号。首次切换独立履约时按[交易部署说明](shared/README.md#交易入站策略)隔离新旧写入。[商品目录](shared/README.md#商品目录部署)按空库初始化十六张表，成组切换目录、交易和前端消费者，核对版本订阅快照、销方绑定、整款选版、支付的交易用途和退款审批字段。Helm 不执行数据库变更。
2. 在 [Base](base/README.md#官方店订阅商业入口) 和 [Shared](shared/README.md#官方店订阅购买) 同时配置 `subscriptionPurchase.enabled`。核对官方店与渠道、支付回调域名、业务库、工作流和镜像摘要。各服务的 `existingSecret` 引用保存在环境 values 中。凭据、商户密钥和双向 TLS 证书分别由对应服务的 Secret 提供，换证后重启工作负载。
3. 按[入站策略交接步骤](shared/README.md#交易入站策略)核对新旧 NetworkPolicy 的实际允许范围。检查 IAM、租户、审计、静态存储、期限校验和商业端口。已有 IAM 按[操作清单](base/examples/README.md)增量授权。套餐、价格、测试账号及订单属于环境数据，不随部署重建。
4. 安装[独立员工站](web/README.md#独立员工站)，分别以买方、卖方及财务身份验证。检查 Base 和 Shared 的 `tenantValidity.observeOnly`。观察模式只记录结果，正式启用到期拦截需关闭观察模式并复验到期与续费入口。升级预演只能检查配置，真实支付、履约与退款需要另行联验。

在仓库根目录安装好 Helm、Python 3 和 PyYAML 后运行三套 Chart 回归。

```sh
for chart in base shared web; do
  python3 -m unittest discover -s "deploy/k8s/$chart/tests" || exit 1
done
```

## 部署 OpenIM

[OpenIM Helm Chart](openim/README.md) 在各环境独立命名空间中提供内网 API、消息网关和持久化组件。

## 部署 Shared 后端

[Shared Helm Chart](shared/README.md) 在各环境独立部署租户员工和成员入口。

## 部署 Base 后端

[Base Helm Chart](base/README.md) 支持按环境部署 20 个基础服务、按依赖启动及自动注册 HTTP 路由。

## 租户有效期

Base 和 Shared 的 Chart 自动向所有服务注入顶层 `project`。默认值是 `oipivot-<环境>`，例如 `dev-base` 和 `dev-shared` 得到相同的 `oipivot-dev`。自定义命名空间或同一环境内有多个项目时，给两套 release 指定相同的 `project`，不同项目分别命名。默认接入服务使用本地缓存，访问同环境的 `base-subscription`，不需要额外 values。

需要覆盖默认值时，可以给两个 Chart 传入同一份环境文件。下例使用已部署的订阅服务，将核验间隔缩短到两分钟。

```yaml
project: school-dev
subscriptionAddress: base-subscription.dev-base.svc.cluster.local:10011
tenantValidity:
  ttlSeconds: 120
```

`tenantValidity.mode` 默认为 `local`，`ttlSeconds` 留空或 0 时为 600 秒，上限 600 秒。本地缓存随机浮动 ±10%，不会超过租户真实到期时间。改用 `header` 或 `cookie` 时，配套调整前端和网关。两种 JWT 模式都通过运行 Secret 挂载组合 PEM。Chart 在 ConfigMap 中仅写文件引用，禁止在 values 中填写 `tenantValidity.key`。运行 Secret 的 `config.yaml` 可覆盖该字段，支持直接填写组合 PEM、`file://` 或 `env://` 引用。更新 Secret 后滚动重启服务。

按 [Base 核验端和调用方](base/README.md#租户有效期)、[Shared 调用方](shared/README.md) 分发凭据并配置跨命名空间访问。精简部署可以显式设置 `tenantValidity.disabled: true`。生产环境还需完成[双向 TLS 和有效期验收](../../docs/tenant-validity.md#上线前检查)。

## 安装网关

APISIX 的 HTTP 访问日志默认只保留方法、路径、主机、状态和耗时等诊断字段。旧环境在开启第三方登录前，先检查 `apisix.apisix.nginx.logs.accessLogFormat` 是否被环境 values 覆盖。升级后检查每个 Pod 实际加载的日志格式。用不含真实凭据的测试参数访问回调路径，确认网关与 Web 日志仅显示路径。同步核对外部负载均衡、日志采集器和跟踪系统，避免再次拼接完整 URL、上游 URI 或 Referer。历史日志按原留存策略限制读取，发现凭据时按安全事件处理，不在工单或测试记录中复制原文。

本机安装使用 Helm、kubectl 和 Go 工具，目标集群要有就绪的 cert-manager、可调度的 Linux/amd64 节点，以及可动态分配文件系统卷的 StorageClass。默认命名空间为 `gateway`。

```bash
go -C deploy/k8s/gateway/tool build -o "$PWD/gateway" .
K=/path/to/kubeconfig
./gateway install "$K"
```

首次安装时，安装器读取集群标为默认的 StorageClass。集群只有一个类时也可自动选用。若有多个类且没有唯一默认值，入口列出可选项。可按下列方式指定任意云上已有的类。默认容量为每个成员 10 GiB。

```bash
kubectl --kubeconfig "$K" get storageclass
./gateway install "$K" --set-string store.storageClass=my-block-storage
```

安装器按可调度节点的可用区和机型分组，逐组创建与正式卷同容量的临时 RWO 卷，以 etcd 的用户身份写入、同步并读回。全部通过后才安装 Helm release。无公网的集群可以通过 `GATEWAY_PROBE_IMAGE` 指定节点可拉取的 BusyBox 镜像。试盘可能产生短时云盘费用。试盘 Pod 和 PVC 在检查结束后回收。如果所选类采用 Retain 或存在待绑定的预置卷，安装器用相同 CSI 参数创建临时 Delete 类，验证后删除。该路径需要创建和删除临时 StorageClass 的权限。

升级仍使用同一条安装命令。安装器继承上次部署传入的 values，本次显式传入的参数优先。安装器读取 StatefulSet 和已有 PVC 的存储类。显式指定不同类会中止升级。更换既有 etcd 存储需要备份、迁移和恢复。若部署使用静态 PV，可事先绑定 `data-gateway-etcd-0` 到 `data-gateway-etcd-2` 三个 RWO PVC。直接运行 Helm 会跳过安装器的试挂与已有卷检查。

## 网关入口和凭据

默认运行两个 APISIX 副本和三个 etcd 成员。每个成员独占一个 PVC。Admin API 和 etcd 使用 ClusterIP，网关数据端口使用 NodePort。对外接入方式可通过 `apisix.service.type` 调整。三个 etcd 成员分散在至少三个独立节点上时，集群可承受任一节点失效。

安装时生成 admin、viewer 密钥并保存在命名空间的 `apisix-admin-credentials`，升级时沿用原值。cert-manager 签发 etcd CA、成员证书和 APISIX 客户端证书，etcd 的客户端和成员连接均使用双向 TLS。默认 Admin API 仅接受回环来源，可用 `kubectl port-forward` 访问。备份时应同时保存 etcd 快照及所需的 Secret。

```bash
kubectl --kubeconfig "$K" -n gateway get pods,pvc,svc,certificate
kubectl --kubeconfig "$K" -n gateway exec gateway-etcd-0 -- \
  /usr/local/bin/etcdctl --endpoints=https://127.0.0.1:2379 --cacert=/tls/ca.crt \
  --cert=/tls/tls.crt --key=/tls/tls.key endpoint health --cluster
kubectl --kubeconfig "$K" -n gateway port-forward service/apisix-admin 9180:9180
```

默认镜像由 main 分支的流水线根据 [镜像锁文件](gateway/images.lock) 同步至天翼云，按 linux/amd64 digest 拉取。每次升级镜像需同步更新锁文件和 [Helm values](gateway/values.yaml)。隔离网络可通过 values 指定可达的 `store.image`、`apisix.image.repository` 和 `apisix.image.tag`。使用私有仓时，可在同一命名空间创建只读拉取 Secret，将名称加入 `apisix.global.imagePullSecrets` 字符串列表。设置 `GATEWAY_NAMESPACE` 可更改命名空间。

## 用 Go Job 发布网关和应用路由

每个环境在 ConfigMap 中维护一个键 `rules.json`。从[网关配置样例](gateway/rules.json)复制，填写本环境的域名，然后启用需要的条目。六份[网关 JSON 模板](gateway/tool/templates/)随工具镜像发布，文件名去掉 `.json` 就是模板名。

### 配置和删除

- `rules` 是列表。每项填写唯一 `id` 和布尔值 `enabled`。ID 为最长 32 个字符的小写字母、数字和短横线，首尾用字母或数字。实际 ID 带命名空间，例如命名空间 `gateway` 的 `admin` 对应 `gateway.admin`。
- `template` 选模板，`parameters` 填该次实例的变量。模板名留空或省略时，填写 `resource`（`routes` 或 `global_rules`）及原生 APISIX 对象 `value`。同一个路由模板可配多个 ID。
- `enabled: false` 会先 GET 指定类型和 ID，存在即 DELETE，已不存在即成功。即使该 ID 由人工创建，显式关闭也会删除它。关闭时可以省略参数；仅含 `{"id":"old-web","enabled":false}` 的条目默认指向路由。关闭全局规则应保留模板名，或填写 `"resource":"global_rules"`。从列表移除条目会让同步跳过该 ID；要下线，请先关闭并成功同步，再移除。
- `settings` 可选，用于多处共用的值。`{"$ref":"hosts.business"}` 引用本文件 `settings.hosts.business`，保留 JSON 类型。`{"$env":"SERVICE_NAME"}` 读取 Job 注入的字符串。APISIX 自己展开 `$host`、`$http_host` 和 `$request_uri`，可以直接写在重定向地址中。

### 网关模板的 parameters

六个内置网关模板都可以省略 `parameters`。工具按字段采用显式配置或模板默认值；域名默认使用演示域名。部署时可以像这样只指定实际域名：`{"id":"admin","enabled":true,"template":"gateway-admin","parameters":{"hosts":["gateway.dev.example.com"]}}`。全局规则启用后作用于这套 APISIX 的全部域名。公网证书由 Certimate 直接管理。

| 模板 | 可配置的 parameters 及默认值 | 默认行为 |
| --- | --- | --- |
| `gateway-admin` | `hosts` 为管理域名数组，默认 `["gateway.example.com"]`。 | Job 从 Helm 的 Admin Service 名、Pod 命名空间和 `clusterDomain` 生成 `ADMIN_HOST`，从 Kubernetes Service 环境变量取得 `ADMIN_PORT`。节点权重为 1。HTTPS 首页跳转 Dashboard，Admin API 继续校验密钥。 |
| `security` | `headers` 为头名到字符串值的对象，默认采用[安全模板中的七项响应头](gateway/tool/templates/security.json)。传入对象时替换整组。 | 全局设置 HSTS、Referrer-Policy、X-Frame-Options 等安全响应头。 |
| `cors` | `allow_origins_by_regex` 为非空正则数组，默认仅匹配完整 Origin `https://portal.example.com`。`allow_methods`、`allow_headers`、`expose_headers` 均默认 `"*"`；`allow_credential` 默认 `false`；`max_age` 默认 5 秒。 | 来源匹配时才发送允许跨域的响应头。 |
| `options-204` | `hosts` 为预检域名数组，默认 `["api.example.com"]`。 | OPTIONS 返回 204，优先级 1000。和 CORS 一起启用时携带匹配来源的响应头。 |
| `force-https` | `hosts` 为来源域名数组，默认 `["api.example.com"]`。 | 优先级 1000000。使用 APISIX 原生 `http_to_https`，GET、HEAD 返回 301，其他方法返回 308。公网 HTTPS 端口默认 443，可通过 `apisix.apisix.pluginAttrs.redirect.https_port` 调整。 |
| `canonical-www` | `hosts` 为来源域名数组，默认 `["example.com"]`；`canonicalUrl` 为目标字符串，默认 `https://www.$host$request_uri`。 | 优先级 99999。例如 `example.com/a?x=1` 跳转到 `https://www.example.com/a?x=1`，返回 301。 |

例如下面的清单使用一个业务域名组，启用 CORS 和 OPTIONS 204，同时撤下一个旧的跳转路由。

```json
{
  "settings": {"hosts": {"business": ["api.example.com"]}},
  "rules": [
    {"id": "cors", "enabled": true, "template": "cors", "parameters": {
      "allow_origins_by_regex": ["^https://portal\\.example\\.com$"],
      "allow_methods": "GET,POST,PUT,OPTIONS", "max_age": 600
    }},
    {"id": "options-204", "enabled": true, "template": "options-204",
      "parameters": {"hosts": {"$ref": "hosts.business"}}},
    {"id": "old-redirect", "enabled": false}
  ]
}
```

### 安装与日常更新

准备环境配置文件，在 `gateway-values.yaml` 填写 `apisix.apisix.admin.allow.ipList`。保留回环来源，同时允许网关和规则 Job 到 Admin Service 的实际集群来源 CIDR。

```bash
K=/path/to/kubeconfig
N=gateway
kubectl --kubeconfig "$K" get namespace "$N" || kubectl --kubeconfig "$K" create namespace "$N"
cp deploy/k8s/gateway/rules.json ./rules.json
# 编辑 rules.json，再创建 ConfigMap
kubectl --kubeconfig "$K" -n "$N" create configmap gateway-rules --from-file=rules.json
GATEWAY_NAMESPACE="$N" ./gateway install "$K" -f gateway-values.yaml --set-string rules.existingConfigMap=gateway-rules
```

安装器会在网关就绪后执行一次 Job。日常在 Kubernetes 控制台编辑 ConfigMap 的 `rules.json` 并保存，再运行 `GATEWAY_NAMESPACE="$N" ./gateway apply "$K"`。预览使用 `./gateway render --dir . --namespace "$N"`；启用了运维入口时，为本地预览提供实际 Admin Service 的 DNS 和端口，例如 `ADMIN_HOST=apisix-admin.gateway.svc.cluster.local ADMIN_PORT=9180 ./gateway render --dir . --namespace gateway`。自定义集群 DNS 后缀时，在网关 values 中配置 `clusterDomain`。预览中的 DELETE 表示期望资源不存在。

### 业务发布

每个业务 Helm release 用同一个工具镜像和自己的 ConfigMap。将[一次性 Job 模板](examples/service-routes-job.yaml)放入业务 Chart 的 `templates/`，安装、升级和回滚后各执行一次。若使用 initContainer，每个新 Pod 会执行注册，Admin API 故障会阻塞 Pod 启动。

| Web、Micro 的 parameters | 类型和用途 |
| --- | --- |
| `hosts`、`service`、`port` | 必填。域名字符串数组、Kubernetes Service 名字符串、1 至 65535 的整数端口。短服务名自动展开为本命名空间的 DNS 名；集群域可通过 `settings.clusterDomain` 指定，默认 `cluster.local`。 |
| `uri` | 路径字符串。`web` 默认 `/*`；`micro` 必填，例如 `/api/member/*`。 |
| `scheme`、`websocket` | 上游协议默认 `"http"`，WebSocket 默认关闭。设 `"websocket":true` 后，连接、发送和读取超时从 36/36/60 秒调整为 36/60/3600 秒。 |

```json
{
  "rules": [
    {"id": "member-api", "enabled": true, "template": "micro", "parameters": {
      "hosts": ["api.dev.example.com"], "service": {"$env":"SERVICE_NAME"},
      "port": 8000, "uri": "/api/member/*"
    }},
    {"id": "site", "enabled": true, "template": "web", "parameters": {
      "hosts": ["portal.dev.example.com"], "service": "portal-nginx", "port": 80
    }}
  ]
}
```

使用 `value` 覆盖模板的原生字段时，对象逐字段合并，数组整体替换。PaaS 应用可按独占域名、API 路径分别选 Web 或 Micro。特殊场景可直接声明原生路由，例如 `{"id":"docs","enabled":true,"resource":"routes","value":{"hosts":["docs.example.com"],"uri":"/*","upstream_id":"docs"}}`。

Job 挂载配置到 `/rules/rules.json`，将 Admin Key 挂载到 `/credentials/admin`，执行 `sync`。业务 Job 的 `GATEWAY_ADMIN_URL` 指向管理服务根地址，`GATEWAY_NAMESPACE` 取规则所属命名空间。命名空间前缀用于标识资源，Admin Key 仍具有网关级权限，应由受信任的发布者使用。只有普通路由的 Job 可关闭 ServiceAccount token 挂载。全局规则的写入归属由网关的 `gateway-rule-owners` ConfigMap 记录。

### 从旧的控制器部署迁移

旧版 `gateway-controller` 会覆盖从 Admin API 管理的配置。先核对使用该控制器的业务资源，将控制器副本数设为零、关闭其 webhook，等待控制器 Pod 退出，再运行网关安装器。验证新路由后可移除旧 `gateway-public-access` release，并清理它原先在 APISIX 中生成的运维路由、Service 和 Upstream。已存在的线上证书继续服务，待 Certimate 的替代证书覆盖全部域名后由证书管理方切换。停用后，业务的 ApisixRoute 资源也将停止自动同步。

曾用 `access.py` 写入入口的环境，旧 ID 为 `oipivot-gateway-admin`。切换前从 Admin API 读取该路由，核对归属标签、域名及 Admin Service 上游；新入口验证通过后，通过 Admin API 删除已核实的旧路由。随后检查旧 ID 返回 404，并验证撤下域名的 HTTPS 管理路径。

## 应用观测

[非生产观测部署](observability/README.md) 提供集群内 OTLP 接收、Grafana HTTPS 入口、数据保留和卷水位保护。

## 安装 Temporal

[Temporal 安装与升级](temporal/README.md)使用外部 MySQL 提供集群内工作流服务，业务 Namespace 默认保留已关闭工作流 30 天。

## 业务审计

[业务审计 Collector](audit-collector/README.md) 通过集群内 mTLS 接收 base-audit 事件，用持久队列投递完整审计事件，默认通过集群内 Service 写入 LGTM，也可选用天翼云 LTS。

## 搜索

[OpenSearch 与 Dashboards](opensearch/README.md) 提供集群内搜索 API，并通过 APISIX 为 Dashboards 注册各环境的 HTTPS 域名。
