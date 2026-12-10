# OIPivot Docker 部署包

业务方可在公共仓的 `deploy/docker/` 直接运行以下命令，或在固定版本的部署包中运行。需要 Docker（支持 linux/amd64）、支持 `config --no-env-resolution` 的 Docker Compose、Bash、Python 3.9 或以上版本、OpenSSL、mkcert 和 curl，并能通过 HTTPS 从默认镜像仓库 `registry.cn-gdgz1.ctyun.cn` 拉取镜像。首次启动前执行 `mkcert -install`，让本机浏览器信任本地证书。平台与租户页面使用已编译的公开镜像。MySQL 初始化只分配库和账号，各后端启动时创建自己的表、索引并读取业务种子。

```sh
# 首次把下面的示例替换为管理员实际手机号
OIPIVOT_ADMIN_PHONE=13800000000 ./base/start.sh
./tenant-web/start.sh
```

平台管理员在本机打开 `https://localhost:8002/staff/login` 登录，初始用户名为 `admin-1000`，首次密码保存在 `base/.local/staff-password`。员工从租户门户 `https://localhost:8011` 登录并选择单位。两个地址默认只监听本机回环，公网部署时由网关分别提供客户域名。启动会自动创建缺少的 `.env.local`。如需自定义，可在首次启动前按 `.env.example` 创建它，在 `base/.env.local` 设置 `PLATFORM_PORT` 和固定的 `COMPOSE_PROJECT_NAME`，租户端口在 `tenant-web/.env.local` 设置 `TENANT_WEB_PORT`。请在首次启动前确定项目名，Docker 按该名称识别数据卷。手机号仅用于初始化原始登录模板，已有管理员和自定义登录配置会继续沿用。

旧版工作台升级后，重新运行初始化会纠正数据集、制品和文件服务旧模板中的默认字段。若这三个容器已经存在，在原部署的 `base` 目录、沿用原 Compose 项目和环境变量执行以下命令，让容器重新挂载更新后的配置。自定义的存储地址或存在新旧键冲突时，请按当前配置核对 `internalEndpoint` 和 `internalEndpointPathStyle`。

```sh
python3 init-local.py
docker compose --env-file .env.local -f compose.yaml up -d --no-deps --force-recreate base-dataset base-artifact base-static
```

FTR 交付版新建平台时，管理员用初始口令登录后，页面会要求输入当前口令和不同的新口令。保存后使用新口令重新登录工作台。重启服务会沿用已设置的口令。部署工具仍需读取 `base/.local/staff-password`，请按部署凭据的权限保管该文件及其备份。升级已有平台时，由管理员自行完成原有账号的口令交接。

再次执行相同的启动命令即可复用密码、加密密钥和数据卷。单项示例为 `./base/start.sh base-notify` 或 `./base/start.sh shared-ai`，`./base/start.sh all` 启动全部 32 个已接入后端（20 个 `base-*` 与 12 个 `shared-*`）。租户宿主无参数调用 `./tenant-web/start.sh` 仅快速拉起默认核心依赖与 `tenant-web`；联调扩展或共享业务时可传入 `./tenant-web/start.sh shared-ai shared-facility` 或 `./tenant-web/start.sh --extended`（等价于 `all`），自动初始化对应 MySQL 库账号并拉起所选后端与 `tenant-web`。扩展服务所需的短信、RTC、设备云、支付渠道、模型或其他外部供应商凭据由业务方填写。部署包按 digest 固定本次打包的后端和基础镜像，升级前保留当前部署包和配套备份。

## 前端运行配置

平台宿主读取 `base/.local/platform-web/env.json`。租户宿主读取 `base/.local/tenant-web/env.json`，并从同目录的 `modules.json` 加载扩展模块。首次启动会创建这两个目录。文件使用可供浏览器读取的 JSON，省略时使用镜像默认配置。修改 `env.json` 后重启对应的 `web` 或 `tenant-web` 容器，再刷新页面。本地 HTTPS 网关按 Compose 服务名路由 API。

两个门户的登录页均可打开随包提供的《启云组织智能中枢个人信息处理说明》。部署单位发布自己的隐私政策后，可在两个宿主的 `env.json` 中设置 `privacyPolicyURL`，指向登录前可读取的正式政策。

## 查看内置数据来源

初装的国家地区、字典和年度日历随 `base-dataset` 镜像交付。部署后，在包根目录执行以下命令，即可从本部署的数据集容器复制该版本的来源说明及许可正文。

```sh
mkdir -p dataset-sources
docker compose --env-file base/.env.local -f base/compose.yaml cp base-dataset:/usr/share/oipivot/licenses/dataset/. dataset-sources/
```

打开 `dataset-sources/README.md` 核对需要的条目。核查客户自行发布的字典时，以客户发布记录、数据提供方和生效日期为准。

## 办理员工资料请求

部署单位在隐私政策中公布实际受理渠道。员工申请查阅、更正、复制或删除资料时，经办人先核验申请人的身份、所属单位和请求范围。单位成员档案、自然人登录账号以及审批等业务记录由不同服务维护，应按申请范围分别核对。

- **查阅与更正**。员工登录后可查阅本人资料。需要更正成员档案时，单位管理员核对员工标识后修改，再由员工登录确认更正结果。
- **提供成员资料副本**。成员管理页按当前部门和筛选条件导出全部匹配的在职员工。成员名支持模糊查询，勾选一行也可能导出多行。经办人应核对单位、员工标识和导出结果；有多条匹配时，另建只含申请人所需字段的文件。重新打开交付文件核对行数、列和工号前导零，再通过已核验的私密渠道交付并取得回执。
- **删除与答复**。获准删除成员档案后，核对业务库中的处理结果，并向申请人说明其他业务记录、删除归档和备份的处理情况及适用期限。恢复旧备份时，按下文的恢复流程复核已办结的删除和撤权请求。

在请求记录中保留办理编号、处理范围、时间和交付结果。员工资料副本保存在双方约定的受控位置。

## 内网 gRPC

默认部署使用当前 Compose 项目的受信网络，后端 gRPC 端口仅在项目网络内访问。只将受信容器加入该网络。服务镜像负责发送调用方身份；平台和租户页面仍通过 HTTPS 与 IAM 登录。需要强工作负载身份的环境可单独配置接收端 `server.grpc.mtls` 和调用端 `grpcClientTLS`，并为各工作负载签发匹配其服务身份的 SPIFFE 证书。

升级到统一 gRPC 身份头时，同批更新 Static、Analysis 和 Artifact，以及 RAG 和 Workflow。业务方应使用同一批部署包内锁定的镜像。平台桶的远程转存使用 `base-static:platform-files` 策略，只授权 `remote_transfer` 写入 `platform-files` 的 `artifact-transfer/tenants` 前缀。初始化会更新旧包的原始默认清单。自定义清单需按实际 Profile、操作和目标目录核对；已登记的数据库策略保留原设置。若升级时复用正在运行的同一 Artifact 镜像，请在初始化后执行以下命令，让容器重新挂载更新后的配置并载入新增策略。

```sh
docker compose --env-file base/.env.local -f base/compose.yaml up -d --no-deps --force-recreate base-artifact
```

审计采集器以 UID 10001 写入和轮换日志。初始化使用本部署固定版本的 Redis 镜像设置审计挂载目录权限，宿主部署账号可读取日志用于冷备份。首次启动、升级旧版可公开写入的目录或跨主机恢复时，需要该镜像已缓存或可拉取。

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
```

旧备份可能包含备份后已删除的员工、已撤销的角色或已下线的文件。恢复演练使用隔离网络和独立的数据服务，尤其要核对恢复配置里的数据库、OBS 桶和短信渠道指向哪里。保持公网入口关闭，限制对原环境和外部通知渠道的出站访问，再启动恢复副本。

```sh
./base/start.sh
./tenant-web/start.sh
```

切回业务前，客户管理员按备份时间至切换时间之间已办结的请求核对恢复副本。用单位和对象标识定位记录，通过对应服务重新执行已批准的删除、停用或撤权动作，并以普通员工身份复核访问结果。例如，删除员工后核对其单位成员关系和部门负责人字段，撤权后核对原权限已失效，下线文件后分别核对业务入口和原件访问。审计记录和需保留的归档按约定期限处理。将备份时间、请求编号、核对结果和未处理事项记入恢复单，有未解决的访问差异时继续隔离该副本。

遇到“请从同一次备份恢复”时，保留现场，用上述流程在干净目标恢复并验证，再切换业务。数据库、对象存储和密钥目录需要来自同一备份。备份后原部署可直接重新启动。

## 安全事件与补丁通知

交付时，由客户运维负责人和供应方安全负责人在双方的交接单登记主值与备岗、受限的书面接报地址和联系人失联时的升级方式。华为云商店项目另登记伙伴向华为通报的书面渠道。用标注「演练」的合成事件核对接收时间、接手人和回执编号，将联系方式保存在双方可访问的交接单中。

| 通知 | 接收方需要看到的内容 |
| --- | --- |
| 事件首报 | 事件编号、发现时间和时区、受影响的部署与服务、可核实的影响、已采取的补救措施、仍待核实的范围、值班联系人和下次更新时间。记录对方接报时间。 |
| 漏洞和补丁 | 漏洞编号、受影响版本或镜像摘要、临时缓解办法、修复版本和摘要、补丁取得渠道、备份与回退步骤、验证方法。收到补丁后核对实际运行的镜像摘要和关键业务。 |
| 处置结果 | 已恢复的功能、证据存放位置、仍有影响的客户或副本、后续负责人与期限。分别留存客户、华为及适用主管部门的通知和回执。 |

发现疑似数据泄露或破坏时，先保全必要的访问记录并立即控制影响。首报中可使用脱敏的对象标识；有效文件链接、口令、访问密钥及客户文件原件应留在受控环境。报告主体按事件等级及适用规定办理首报、续报和结案。因伙伴原因发生客户数据安全事件时，伙伴同步通知华为云。[国家网络安全事件报告管理办法](https://www.cac.gov.cn/2025-09/15/c_1759583017717009.htm)

涉及云商店交付的产品漏洞，由伙伴按华为云商家规范分级跟踪首次响应、临时方案与正式修复。计划公开披露安全问题时，提前至少 72 小时书面通知华为，补丁通过正式版本发布渠道通知华为。事件首报和补救从发现时开始。独立部署客户收到补丁通知后，可凭下列命令核对指定容器的镜像信息，将结果随复验回执交给值班人。[华为云商家规范附件一第 4 条](https://www.huaweicloud.com/declaration/specification.html)

```sh
# 在已部署的 base 目录运行，按补丁通知替换服务名
service=base-iam
container_id=$(docker compose --env-file .env.local -f compose.yaml ps -q "$service")
docker inspect --type container --format '{{.Config.Image}} {{.Image}}' "$container_id"
docker image inspect --format '{{json .RepoDigests}}' "$(docker inspect --type container --format '{{.Image}}' "$container_id")"
```

## 维护者打包

需要归档并锁定镜像时，在仓库根目录安装 PyYAML，执行 `python3 deploy/docker/package.py --tag dev --pull`。产物为 `out/oipivot-docker.tar.gz`。省略 `--pull` 会优先使用本机已拉取镜像的仓库摘要。流水线可通过 `--output` 指定导出位置。
