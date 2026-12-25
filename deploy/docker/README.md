# OIPivot Docker 部署包

工作台通知依赖 base-im 和 OpenIM。独立部署包不包含 OpenIM，联调脚本和说明见公共仓同版本的 `deploy/docker/openim/`。

业务方可在公共仓的 `deploy/docker/` 直接运行以下命令，或在固定版本的部署包中运行。需要 Docker（支持 linux/amd64）、支持 `config --no-env-resolution` 的 Docker Compose、Bash、Python 3.9 或以上版本、OpenSSL、mkcert 和 curl，并能通过 HTTPS 从默认镜像仓库 `registry.cn-gdgz1.ctyun.cn` 拉取镜像。首次启动前执行 `mkcert -install`，让本机浏览器信任本地证书。平台与租户页面使用已编译的公开镜像。MySQL 初始化只分配库和账号，各后端启动时创建自己的表、索引并读取业务种子。

```sh
# 首次把下面的示例替换为管理员实际手机号
OIPIVOT_ADMIN_PHONE=13800000000 ./base/start.sh
./tenant-web/start.sh
```

平台管理员在本机打开 `https://localhost:8002/staff/login` 登录，初始用户名为 `admin-1000`，首次密码保存在 `base/.local/staff-password`。员工从租户门户 `https://localhost:8011` 登录并选择单位。两个地址默认只监听本机回环，公网部署时由网关分别提供客户域名。启动会自动创建缺少的 `.env.local`。如需自定义，可在首次启动前按 `.env.example` 创建它，在 `base/.env.local` 设置 `PLATFORM_PORT` 和固定的 `COMPOSE_PROJECT_NAME`，租户端口在 `tenant-web/.env.local` 设置 `TENANT_WEB_PORT`。请在首次启动前确定项目名，Docker 按该名称识别数据卷。手机号仅用于初始化原始登录模板，已有管理员和自定义登录配置会继续沿用。

### 使用本机 HTTPS 域名

在 `base/.env.local` 设置 `OIPIVOT_LOCAL_DOMAIN=local.example.test`，然后运行 `./deploy/docker/tenant-web/start.sh --extended`（部署包中运行 `./tenant-web/start.sh --extended`）。租户使用 `https://local.example.test/`，平台使用 `https://platform.local.example.test/staff/login`。首次部署仍按上面的步骤初始化管理员。两个门户复用租户 Nginx 的回环 80/443，HTTP 自动跳转到 HTTPS，原来的端口也可用。

启动脚本检查两个域名的系统解析，必要时申请管理员权限追加本机 hosts，同时调用 mkcert 安装本机 CA、签发域名证书。证书到期前 30 天会重新签发。每个域名的门户证书和扩展配置保存在运行目录的 `domains/<域名>/`，Compose 将对应的文件挂载给存储、AI、协作和资源服务。使用自定义 YAML 配置的部署需要 PyYAML，默认生成的 JSON 配置只需 Python 标准库。清除 `OIPIVOT_LOCAL_DOMAIN` 后重新全量启动即可切回端口访问；如需释放域名，移除本机 hosts 中相应的映射。


旧版工作台升级后，重新运行初始化会纠正数据集、制品和文件服务旧模板中的默认字段。若这三个容器已经存在，在原部署的 `base` 目录、沿用原 Compose 项目和环境变量执行以下命令，让容器重新挂载更新后的配置。自定义的存储地址或存在新旧键冲突时，请按当前配置核对 `internalEndpoint` 和 `internalEndpointPathStyle`。

```sh
python3 init-local.py
docker compose --env-file .env.local -f compose.yaml up -d --no-deps --force-recreate base-dataset base-artifact base-static
```

再次执行相同的启动命令即可复用密码、加密密钥和数据卷。单项示例为 `./base/start.sh base-notify` 或 `./base/start.sh shared-ai`，`./base/start.sh all` 启动当前部署版本编排的全部后端。租户宿主无参数调用 `./tenant-web/start.sh` 仅快速拉起默认核心依赖与 `tenant-web`；联调扩展或共享业务时可传入 `./tenant-web/start.sh shared-ai shared-facility` 或 `./tenant-web/start.sh --extended`（等价于 `all`），自动初始化对应 MySQL 库账号并拉起所选后端与 `tenant-web`。扩展服务所需的短信、RTC、设备云、支付渠道、模型或其他外部供应商凭据由业务方填写。部署包按 digest 固定本次打包的后端和基础镜像，升级前保留当前部署包和配套备份。

## 前端运行配置

平台宿主读取 `base/.local/platform-web/env.json`。租户宿主读取 `base/.local/tenant-web/env.json`，并从同目录的 `modules.json` 加载扩展模块。首次启动会创建这两个目录。文件使用可供浏览器读取的 JSON，省略时使用镜像默认配置。修改 `env.json` 后重启对应的 `web` 或 `tenant-web` 容器，再刷新页面。本地 HTTPS 网关按 Compose 服务名路由 API。

## 租户有效期

默认启动 `base-subscription` 并启用本地校验。在 `base/.env.local` 配置 `OIPIVOT_PROJECT`（默认 `oipivot-local`）和 `TENANT_VALIDITY_MODE`。项目标识与 Compose 命名数据卷的 `COMPOSE_PROJECT_NAME` 相互独立。平台管理入口始终可用。官方单位长期有效，普通单位需要在平台开通服务或设为免订阅。

启动脚本自动选择模式。员工宿主在容器启动时合并 `extensions.tenantValidity`，保留其他运行配置。切换模式后用同一组环境配置重新运行后端和员工宿主的启动命令。直接调用 Docker Compose 时，按下表同时传入环境变量和相应文件。

| `TENANT_VALIDITY_MODE` | 运行方式 | 在 `base/compose.yaml` 后追加 |
| --- | --- | --- |
| `local`（默认） | 业务服务在本机缓存期限 | 无 |
| `header` | 无状态 JWT | [JWT 配置](base/compose.tenant-validity.jwt.yaml) |
| `disabled` | 精简部署，移除订阅服务并关闭校验 | [精简配置](base/compose.lite.yaml) |

本地模式无需密钥，默认缓存 600 秒并随机浮动 ±10%，最晚到实际服务截止。JWT 模式首次在目标机运行 [`./base/tenant-validity/generate-keys.sh`](base/tenant-validity/generate-keys.sh)。部署包不含密钥。脚本默认在 `base/.local/tenant-validity` 新建凭据并拒绝覆盖。自定义目录时，先导出与 Compose 一致的绝对路径 `OIPIVOT_LOCAL_DIR`。订阅服务只读挂载 `signer.pem`，业务服务只读挂载 `verifier.pem`，两份文件均含范围密钥，均需保密。

例如在部署包的 `base` 目录检查完整编排和精简编排。

```sh
docker compose --env-file .env.local -f compose.yaml --profile extended config --quiet
TENANT_VALIDITY_MODE=disabled docker compose --env-file .env.local -f compose.yaml -f compose.lite.yaml --profile extended config --quiet
```

内网地址在 [http.yaml](base/tenant-validity/http.yaml) 调整，允许核验的调用方在 [subscription.yaml](base/tenant-validity/subscription.yaml) 配置。租户服务不依赖订阅，审计服务仅在员工 HTTP 请求时核验。生产环境需为核验链路配置双向 TLS。

## 内网 gRPC

审批对工作流的受控调用强制使用平台双向 TLS。运行本机初始化时会在私有配置目录生成两套独立的证书材料。工作流只读挂载 `workflow-server-tls`，审批只读挂载 `workflow-client-tls`。内部端口 13010 校验审批证书的 SPIFFE 身份，10010 仍供任务、RAG 等调用。已有本机环境先运行 `python3 deploy/docker/base/init-local.py`，再重建两个服务的容器。测试证书仅供本机使用。

默认部署使用当前 Compose 项目的受信网络，后端 gRPC 端口仅在项目网络内访问。只将受信容器加入该网络。服务镜像负责发送调用方身份；平台和租户页面仍通过 HTTPS 与 IAM 登录。需要强工作负载身份的环境可单独配置接收端 `server.grpc.mtls` 和调用端 `grpcClientTLS`，并为各工作负载签发匹配其服务身份的 SPIFFE 证书。

升级到统一 gRPC 身份头时，同批更新 Static、Analysis 和 Artifact，以及 RAG 和 Workflow。业务方应使用同一批部署包内锁定的镜像。平台桶的远程转存使用 `base-static:platform-files` 策略，只授权 `remote_transfer` 写入 `platform-files` 的 `artifact-transfer/tenants` 前缀。初始化会更新旧包的原始默认清单。自定义清单需按实际 Profile、操作和目标目录核对；已登记的数据库策略保留原设置。若升级时复用正在运行的同一 Artifact 镜像，请在初始化后执行以下命令，让容器重新挂载更新后的配置并载入新增策略。

```sh
docker compose --env-file base/.env.local -f base/compose.yaml up -d --no-deps --force-recreate base-artifact
```

审计采集器以 UID 10001 写入和轮换日志。初始化使用本部署固定版本的 Redis 镜像设置审计挂载目录权限，宿主部署账号可读取日志用于冷备份。首次启动、升级旧版可公开写入的目录或跨主机恢复时，需要该镜像已缓存或可拉取。

### 交易与履约

首次使用独立履约时，先停旧交易入口及 Worker，使用空的交易库与履约库。不要让两版同时写入。履约只向交易开放内网 10118，主 Compose 已为双方挂载各自的证书。目录和支付有其他 gRPC 调用者，启用交易前要先为这些调用者准备客户端证书。未准备好时保持店铺停卖。

在新项目中，按上面的首次启动步骤初始化配置与依赖。运行 `./base/start.sh shared-trade` 准备业务库。然后在部署包根目录叠加 `base/compose.trade.yaml`，目录的双向 TLS 由主 Compose 配置，叠加层将 `base/trade-server.yaml` 挂载到支付，另为支付访问目录挂载专用客户端证书。库存可[独立启用](base/README.md#库存管理)。平台配置直联白名单和服务商凭据，租户管理员在员工管理台逐店授权，获权员工按支付方式绑定已核准商户。以下命令适用于默认本地模式，使用域名、精简模式或 JWT 时要保留相应的环境变量和叠加文件。

官方店订阅购买默认为关闭。需启用时，在 `base/.env.local` 写入 `OIPIVOT_SUBSCRIPTION_PURCHASE=true`，使用 `local` 或 `header` 模式。用 `python3 base/init-local.py --print-dir` 初始化本机独立证书，在本地目录的 `extended/subscription/config.yaml` 合并 `{"extra":{"commerce":{"shops":[{"realm":"default","sellerTenantID":"10000","shopID":"shop001"}]}}}`，用实际官方单位和店铺 ID 替换示例。执行 `./base/start.sh shared-trade` 时会自动叠加交易配置。目录、交易和履约各自使用独立客户端证书访问 `base-subscription:13011`。官方店也需在管理台完成员工授权和收款绑定。停止新销售时先移除登记，保留监听器处理在途订单和售后。手动部署普通交易的精简模式需将 `compose.lite.yaml` 放在交易叠加文件之后。

```sh
docker compose --env-file base/.env.local -f base/compose.yaml -f base/compose.trade.yaml \
  --profile extended up -d --no-deps --force-recreate shared-catalog shared-payment shared-fulfillment shared-trade
```

后续重建目录和支付也要带上同一叠加层。核对交易能够核价、查付和按单查证履约后再开售。部署包只带配置文件，证书由初始化脚本在本机单独生成。正式部署另行签发和轮换，禁止把本机测试凭据带入生产。

支付宝商家授权回跳地址为 `https://<回调域名>/api/shared/payment/callback/alipay/authorize`，域名须与支付服务的 `extra.callbackBaseURL` 一致。[员工网关](tenant-web/nginx.conf.template)只对这条回跳路径开放 GET，保留原始查询串，不转发登录信息。应用网关撤销通知仍使用 POST `/api/shared/payment/callback/alipay/revoke`。上层 HTTPS 网关须同步配置，所有代理均应从日志中排除查询串和 Referer。默认回环地址无法接收公网通知。

## 备份与恢复

在部署包目录执行下列命令。备份包含私钥与业务数据，目录应放在仅管理员可读的加密存储。先停止本项目全部容器，保留数据卷。备份工具会拒绝复制仍在使用的卷。

```sh
docker compose --env-file base/.env.local -f base/compose.yaml --profile extended stop
# 已启动租户宿主时也停止它
docker compose --env-file base/.env.local --env-file tenant-web/.env.local -f base/compose.yaml -f tenant-web/compose.yaml stop tenant-web
python3 backup.py backup /安全目录/oipivot-backup
```

恢复时解压同版部署包到空目录，使用已停止的原项目以外的新项目名，或在新机器上使用原项目名。备份会记录原部署的环境文件。用环境变量可以指定恢复演练的项目名及端口；后续每次操作都要使用同一组设置。恢复会先验证文件校验和，目标已存在配置或卷时会停止。备份的端口及域名保存在配置里，迁移到其他浏览器时须信任原 HTTPS 公共根证书 `base/.local/web-tls/rootCA.pem`（旧安装可从原机 mkcert 获取）。

```sh
export COMPOSE_PROJECT_NAME=oipivot-restored
python3 backup.py restore /安全目录/oipivot-backup
./base/start.sh
./tenant-web/start.sh
```

遇到“请从同一次备份恢复”时，保留现场，用上述流程在干净目标恢复并验证，再切换业务。数据库、对象存储和密钥目录需要来自同一备份。备份后原部署可直接重新启动。

## 维护者打包

需要归档并锁定镜像时，在平台实现仓根目录执行 `make deploy ARGS="pack --tag dev --pull"`。产物为 `out/oipivot-docker.tar.gz`。省略 `--pull` 会优先使用本机已拉取标签的 SWR digest。流水线可通过 `--output` 指定导出位置。
