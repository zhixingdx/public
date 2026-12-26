# Web 站点

每个站点使用独立 Helm release，同一命名空间可同时运行不同来源的站点。例如在 dev-web 中安装 web-platform 和 web-tenant-web，分别指定各自的域名。在 test-web、poc-web 中使用该环境的域名和制品目录。每个域名只分配给一个 Web release。

## 部署

在目标命名空间提供 Secret `web-route-admin`，键名为 `admin`。只有路由同步 Job 挂载它。DNS 指向 APISIX，入口 HTTPS 证书沿用网关现有的外部管理方式。将以下内容存入环境自有的 values 文件，使用已发布的镜像摘要或 S3 版本目录。

```yaml
# platform.yaml
hosts: [platform.dev.example.com]
mode: s3
s3:
  originHost: static-bucket.s3.example.com
  prefix: oipivot/web/platform/dev
```

```yaml
# tenant.yaml
hosts: [dev.example.com]
mode: nginx
nginx:
  image: registry.example.com/team/web-tenant-web:dev
```

```sh
helm upgrade --install web-platform deploy/k8s/web -n dev-web -f platform.yaml --wait
helm upgrade --install web-tenant-web deploy/k8s/web -n dev-web -f tenant.yaml --wait
```

运行 Nginx 时，`nginx.resources` 中的 `ephemeral-storage` 默认请求 `64Mi`、上限 `512Mi`，其中 `/tmp` 的磁盘型 `emptyDir` 由 `nginx.tmpSizeLimit` 限至 `128Mi`。按并发和节点余量调整，给容器日志留出空间。升级时合入新默认值。使用 S3 且关闭 `nginx.keepWarm` 时不部署该容器。

S3 使用桶的虚拟主机域名、HTTPS 和匿名可读的公开对象。工具校验回源证书。若网关只信任内部 CA，在环境 values 的 `s3.caCertificate` 中填入回源证书链受信任的 PEM 根证书，或在命令中传 `--set-file s3.caCertificate=trusted-root.pem`。使用环境的信任库取得该公开证书。平台和租户的制品目录分别为 `oipivot/web/platform/<tag>` 和 `oipivot/web/tenant-web/<tag>`，与 Web 发布流水线一致。

从已上线的 Nginx 切到 S3 时，保留原镜像配置，先用 `mode: s3` 和 `nginx.keepWarm: true` 升级。验证首页、深链接、JS 和部署配置后，将 `nginx.keepWarm` 设为 false 再升级，Helm 即回收 Nginx Pod 和 Service。恢复 Nginx 时使用原镜像摘要并以 `--wait` 升级，或回滚到原 Nginx 修订。

## 独立员工站

[员工站点](../../../docs/tenant-web-site.md)的独立登录入口使用 `<租户标签>-t.<后缀>`。每个站点一个 Web release，放在 `<环境>-web`，上游是同环境的 `<环境>-base` 和 `<环境>-shared`。统一站和平台站无需配置 `staffSite`。

1. 在 Base 设置 `services.tenant.config.extra.siteDomainSuffix`，与站点域名的后缀一致。准备 DNS、HTTPS、原始租户 ID 和实际所属渠道。标签按 [SiteIDLabel](../../../backend/pkg/tenant/site.go) 生成，例如 `Ab_1` 使用 `id-41625f31-t.dev.example.com`。每个 release 只接受一个明确域名。不要把同一域名同时配给 Base 或 Shared 的统一入口、其他 Web release 或兜底路由。
2. 先完成[交易入站](../shared/README.md#交易入站策略)、[官方店订阅购买](../shared/README.md#官方店订阅购买)和[员工菜单与操作授权](../base/examples/README.md)。店铺登记、销方核准与绑定、员工授权、经营开关、网点和陈列由统一管理入口办理，平台另行配置套餐可售状态。员工独立站的[固定路径](staff-http.yaml)包含订阅、模型管理、智能体广场、本人进度、按独立 IAM 动作授权的运行诊断、隔离试验、评测资产、评测实验和项目助手。独立站开放项目设置读写、按操作查询候选绑定、本人项目列表与详情、创建与启动项目、拆解与采纳任务和交付物、进展起草与记录、项目问答。各项仍须当前 IAM 和项目业务资格。治理、审批和其他项目动作走统一站。评测实验只接入[员工操作](../base/examples/README.md)，不转发内部领题、证据或补交接口。独立站的智能体动态路径只允许已上架 ID 的 GET 名片和 POST 对话。
3. 从[示例](../examples/staff-web-values.yaml)复制一份环境配置，替换域名、租户、渠道和镜像摘要。构建镜像时须选 `--target tenant-web`。发布流水线已经选用该目标。员工独立站要求 Nginx 模式，使用 `/usr/share/nginx/html-tenant`。旧单入口镜像无此目录，现有 S3 流水线仅发布统一站。
4. 先执行服务端预演，核对角色和原有规则，再执行升级。以下为 Helm 3 命令，传入完整的站点配置。

```sh
helm upgrade --install web-acme deploy/k8s/web -n dev-web -f acme.yaml --reset-values --dry-run=server --hide-secret
helm upgrade --install web-acme deploy/k8s/web -n dev-web -f acme.yaml --reset-values --atomic --timeout 5m
```

| 站点配置 | 额外开放范围 |
| --- | --- |
| `staffSite.enabled: true` | 员工登录和退出、本人菜单、服务期限和资源包、订阅选购、续期、本人订单及售后、模型管理、智能体广场和项目助手的配置、建议与采纳 |
| `staffSite.seller` | 读取本人店铺及原单范围，订阅商品草稿与上传、发布、整款选版与预览、复售、定价和上下架，销售订单、售后及退款复核 |
| `staffSite.finance` | 读取本人店铺及原单范围，交易收退款查询与财务审核 |
| `staffSite.passwordChange` | 员工修改密码 |
| `staffSite.thirdPartyLogin` | 已有 IAM 第三方登录授权和授权码换票 |

员工站的 `env.json` 由同一组站点开关写入 `extensions.staffSeller` 与 `extensions.staffFinance`。独立员工站默认以 `extensions.tenantValidity=local` 读取有效期，也可选择 `header`。页面仅在值为布尔真时显示对应入口，缺省关闭。手工设置与路由冲突时拒绝渲染。页面可见性不授予员工权限，IAM、店铺范围及原经营期仍由服务逐次核实。

后四项默认关闭。网关只接受 HTTPS，在同一域名下按方法和路径转发，保留原 Host，清理外来身份头并写入绑定的租户和渠道。请求 Cookie 和响应 Set-Cookie 会被清除，租户有效期采用默认本地模式或 Header。员工身份、经营范围和分岗审批仍由后端核验。

两个独立站只允许同源页面嵌入。网关全局 `security` 规则会重写上游响应头，独立站在页面路由和 Nginx 使用相同的来源策略。部署后从浏览器检查首页、登录页和深链的最终 `Referrer-Policy`。员工站应为 `no-referrer`，成员站应为 `same-origin`，两站仍保留网关的 HSTS 等其他防护。

员工站保留服务商发现接口。启用 IAM 第三方应用前，须按[员工站登录配置](../../../docs/tenant-web-site.md)确认回调地址，按[网关日志说明](../README.md#安装网关)核对各层不记录授权码和查询参数，先开启 `thirdPartyLogin`。环境中的 `moduleVersionsUrl` 决定加载哪些远程代码，仅限具备发布权限的人员配置，默认使用镜像内的 `/module-versions.json`。

### 接管与回退

- 独立站类型和域名固定。统一站需要独立入口时，新建 release。原站使用后处理脚本时，保留原 release 名，在完整 values 中写入相同的站点绑定与岗位开关，停用后处理脚本。服务端升级读取本 release 的现有路由与卸载清单，逐条沿用原员工站 API 规则 ID。新规则 ID 按 release 名和方法组生成。禁止自行指定前缀。离线渲染无法核对原站，接管时必须先做服务端预演。
- 手工站点第一次升级保持原权限范围。原修订缺少新岗位的路由 ID 时，先按现有权限完成接管，再升级开启岗位。切换开关时会回收不再使用的路由。每个站点使用自己的 Nginx，原先共用其他站点静态服务的站点会新增 Deployment、Service 和配置。保留原镜像与手工挂载的静态文件直至回退窗口结束。
- 验证站点品牌、深链刷新、菜单、期限、资源包和订单页。确认未开放的岗位接口和跨租户请求被拒绝。使用 `helm rollback` 逐版回退，避免跨过首次接管修订或跳到另一类站点，早期手工修订无法回收后来新增的 ID。停用整站用 `helm uninstall`，保留删除钩子及同步凭据，确认页面和 API 路由均已移除。

## 独立成员站

[成员 Web](../../../frontend/project/member-web/README.md) 使用 `<租户标签>-m.<后缀>`，与员工站分开安装。两者都只接受 HTTPS，按域名精确匹配。示例中的 `acme-m.dev.example.com` 与 `acme-t.dev.example.com` 可以属于同一单位。域名标签使用相同的 [SiteIDLabel](../../../backend/pkg/tenant/site.go) 编码。通配 DNS 或证书只负责解析和 TLS，接入时逐站配置。

1. 在 [Base](../base/README.md#独立站点与成员服务入站) 设置 `memberSite.enabled: true`，核对来自 Shared 的服务及端口。在 [Shared](../shared/README.md#独立成员站) 启用 frontend、member 及所需业务服务，配置 `services.frontend.config.extra.siteDomainSuffix`，本例为 `dev.example.com`。检查运行时 Secret 有无同名覆盖项。员工站另用 Base 租户服务的后缀。
2. 为站点准备 DNS、证书、对应租户和渠道。核查 APISIX 中该域名没有被其他 Web release、`gateway.portalHost` 或通配 API 路由接管。不同 release 的规则会同时生效，较宽的兜底规则可能放行独立站未登记的路径。
3. 从[成员站示例](../examples/member-web-values.yaml)复制环境 values，指定 `web-member-web` 镜像摘要。保持 `staffSite` 关闭。仅支持 `mode: nginx`，使用 `/usr/share/nginx/html`。以下命令从仓库根目录执行。

```sh
helm upgrade --install web-acme-member deploy/k8s/web -n dev-web -f acme-member.yaml --reset-values --dry-run=server --hide-secret
helm upgrade --install web-acme-member deploy/k8s/web -n dev-web -f acme-member.yaml --reset-values --atomic --timeout 5m
```

页面的 `/env.json` 自动写入原始 `tenantID`、`realm`、`siteDomain`、`siteDomainSuffix` 和同源 `apiBaseURL: /api`。可通过 `nginx.env` 补充公开配置，如 `extensions.catalogShops`。与绑定冲突时部署失败。有效期采用默认本地模式或 `nginx.env.tenantValidity: header`。Cookie 传输不适用于这两类独立站。

### 成员路由边界

- [成员服务清单](member-http.yaml)列出可接入的服务和 GET 操作。12 个服务的路径来自 [Shared Portal 清单](../shared/http-routes.yaml)，成员登录、智能体广场、本人问答进度和文章操作按 [Docker 成员入口](../../docker/member-web/nginx.conf.template)单独列明。端口取自 [Shared 服务目录](../shared/catalog.yaml)。规则按服务和方法分组，仅允许明确的 GET、POST，保留原 Host，关闭网关自动重试。成员站不接入 Base 控制面、员工 Manage 和支付财务 Portal。
- 网关清理外部传入的身份与转发头，按站点写入租户和渠道。保留 Authorization、成员当前身份、语言、客户端标识和有效期头，日历本人操作额外保留幂等键。智能体名片和对话额外保留 Accept、A2A-Version 与 A2A-Extensions。上游重新核验成员账号和当前身份。网关不转发 Cookie，响应移除 Set-Cookie。
- 新增路径时同时核对对应后端绑定、Docker 和 Web 测试。源码使用相对符号链接 `shared-http.yaml`、`shared-services.yaml`，请保留相邻 Shared 目录。用 `helm package deploy/k8s/web` 生成独立部署包，Helm 会将两个文件的实际内容写进包。Shared 路径或端口调整后重新打包并升级相应 Web release。

### 成员站复验与回退

首次打开默认域名时，前端服务可能自动初始化并发布该租户的成员站。使用已授权的测试租户核验首页、语言切换、`/zh/login`、`/zh/member/catalog` 和 `/zh/member/trade`。在两个站点分别核对应用 ID、站点品牌和成员归属。检查未登记路径、错误 HTTP 方法、员工与财务接口不能访问。页面和配置不缓存，带版本的 JS、CSS 可复用。

升级需保留原站类型和域名。变更域名先用独立 release 验证，再卸载旧站回收规则。使用 `helm rollback` 回退同一站点，卸载保留路由清理钩子。回退 Web 不会撤销已经发布的业务页面或订单。

## 路由与验收

工具模板 `web-s3` 读取 `hosts`、`originHost`、`prefix` 三个参数。S3 模式直接从网关转发到目标桶，Nginx 模式使用当前命名空间的 Service DNS。页面路由 ID 固定为 `<namespace>.<release>`，随安装、升级和回滚同步，卸载时删除。切换来源会更新同一条路由。

GET 和 HEAD 可读取首页、部署 JSON 和静态文件。以文件扩展名结尾的路径和 `/assets/` 下的路径按原路径读取，缺失资源返回源站错误。其余页面路径读取 `index.html`。网关为 `/api`、`/apisix` 和 `/.well-known` 保留独立入口。S3 回源剥离浏览器会话和查询参数，以 inline 方式提供页面。

验证时从公网域名打开首页及深链接，对比首页引用的 JS/CSS 与对应源站文件内容。Nginx 可用 `nginx.env` 配置同域 `/env.json`；S3 使用项目 `html-modes.json` 生成的入口，默认文件为所选环境的 `index.html`。租户还会加载模块清单及版本表。租户统一站启动依赖 Base 提供 `/api/base/tenant/portal/realm/current` 和 `/api/base/user/portal/id/create`。这两个地址返回网关 404 时，应检查该环境的 Base 路由与 Realm 配置。
