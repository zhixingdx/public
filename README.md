# Pivot 行业开发 SDK

Go 模块 `github.com/zhixingdx/public` 在同一版本下提供 `api` 的协议与客户端、`pkg` 的公共运行库和 `ent` 的注解与驱动。使用根目录 go.mod 声明的 Go 工具链或更新版本。

在独立项目中添加需要的包。例如使用整套版本的审计客户端。

```sh
go get github.com/zhixingdx/public/api/base/audit/v1@v0.3.1
go list -m github.com/zhixingdx/public
```

把源码中的导入路径写成 `github.com/zhixingdx/public/api/base/audit/v1`。执行 `go mod tidy` 后提交项目的 go.mod 和 go.sum，锁定实际解析版本。生产项目请使用已验证的整套版本标签。分支和组件标签按公开仓的提交解析，切换前核对实际选中的版本。

公共 Proto 及依赖锁位于 api 目录。行业服务可使用 InternalService 的 gRPC 客户端，调用仍需受信网络、工作负载证书和对应方法的权限，租户边界由服务端校验。请勿将内部方法暴露为公网 HTTP 接口。

## 创建独立行业服务

使用本仓库 [Releases](https://github.com/zhixingdx/public/releases) 中同一整套版本的 `pivot-dev`。从 v0.3.1 开始可一键创建首个服务。组件标签只标记 SDK 快照。整套预发布需要显式选择完整版本，默认安装最新稳定版。根模块支持 v0 和 v1。

先从所选版本下载并检查安装脚本。macOS、Linux 执行 `sh install.sh`，Windows 用 PowerShell 执行 `.\install.ps1`。如需指定版本，把已发布的整套标签作为第一个参数。脚本核对当前平台压缩包的 SHA256SUMS 和程序版本后安装到用户目录。将 `$HOME/.local/bin` 或 `%LOCALAPPDATA%\Pivot\bin` 加入 PATH。支持 amd64 和 arm64。也可以手工校验和解压相同版本的安装包。保留原安装包和工程锁文件以便一起回退。

首次使用需安装 Go 和以下工具。三个协议工具应放在同一目录，使用绝对路径设置 PIVOT_PROTO_BIN，或将该目录加入 PATH。首次生成会按固定版本下载 Kratos 插件和 Buf 依赖，需要访问 Go 模块代理及 Buf Registry。

```sh
export PIVOT_PROTO_BIN="$HOME/.local/pivot/proto"
mkdir -p "$PIVOT_PROTO_BIN"
GOBIN="$PIVOT_PROTO_BIN" go install github.com/bufbuild/buf/cmd/buf@v1.76.0
GOBIN="$PIVOT_PROTO_BIN" go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
GOBIN="$PIVOT_PROTO_BIN" go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2

pivot-dev version
pivot-dev new edu --module example.org/edu --service course
cd edu
pivot-dev doctor
go mod tidy
pivot-dev check generated edu/course
go test -mod=readonly ./...
go build -mod=readonly -o ./out/course ./backend/edu/course/cmd/app
```

指定 `--service course` 时，工具先在临时目录完成初始化、代码生成和服务链接，成功后写入新项目及 README。不会覆盖已有目录。保留分步用法，在父目录运行 `pivot-dev new edu --module example.org/edu`，再进入 edu 依次执行 `pivot-dev init edu/course` 和 `pivot-dev generate edu/course`。同一模块新增服务时只需 init 和 generate，并在生成前分配独立端口。

`new` 创建独立的 go.mod 和 go.sum，锁定 CLI 对应的公开 SDK。请把示例模块换成自己的仓库路径。不要在首次生成前执行 tidy。行业名和服务名使用小写字母开头的字母数字组合。修改 `backend/edu/course/tables` 中的表和注解，再次执行 `pivot-dev generate edu/course`。服务首次生成的手写脚手架由项目维护。派生的 Ent、协议、Go 绑定和 Wire 文件随输入一起提交。检查命令也可写成 `pivot-dev generate edu/course --check`。同一项目的命令在模块根目录运行。生成会编译执行项目的表定义，只应在受信项目使用。

在[项目目录与开发流程](https://zhixingdx.github.io/public/guide/start/)查看完整示例。启动前用 `-conf` 指定独立运行配置，服务目录里的 config.yaml 仅用于代码生成。

升级请同时更新工具和工程中锁定的根模块，在分支中重新生成并复核差异。工具拒绝浮动版本、与 CLI 不符的 SDK、子模块及本地 replace。协议客户端可独立使用，运行行业服务所需的数据库、服务身份和访问授权需在对应环境另行配置。

## 从旧项目迁移

先在独立分支保留原有 go.mod、go.sum、生成输入和构建结果。用当前版本工具创建一个空白项目，比对行业、服务目录和模块声明。旧项目需要迁移手写调用并重新生成派生文件，单独更新 SDK 版本不足以完成迁移。

1. 移除 `github.com/zhixingdx/public/api`、`/pkg` 和 `/ent` 三个独立的 require。只锁定 `github.com/zhixingdx/public`，保留公共包导入路径。升级工具链至根模块要求的 Go 版本，参照新工程登记 Wire 工具与依赖。
2. 将配置包导入改为 `github.com/zhixingdx/public/api/config/v1`，Go 包名仍是 `config`。按当前绑定核对 `GetTenantId`、`OperationId` 等字段及访问器。
3. 把表、注解和手写协议移入独立服务，在新工作目录先生成一次。把手写业务逻辑迁入新脚手架，逐项核对旧端口、服务名和鉴权。避免直接修改旧的自动生成文件。数据库按 `ent/driver.Open` 的配置和关闭函数接入。普通审计随业务事务入队，敏感操作使用同步必达审计，迁移时应核对业务库的 outbox 表和工作流配置。
4. 需要调用中枢内网服务时，用 `api/rpcclient.ConnectWithConfig` 建立带目标服务身份的连接，退出时关闭。以 `base-dataset` 地区批量回显为例，使用 `api/base/dataset/v1` 中的 `NewDatasetInternalServiceClient(conn)`、`LookupPublicRegions` 和 `LookupPublicRegionsRequest{Codes: codes}`，每次 1 到 200 个编码。公开地区数据仍要求工作负载身份与方法授权。审计读取通过 `NewAuditInternalServiceClient(conn)`，并按方法携带租户上下文。
5. 完成生成后运行 `go mod tidy`、`pivot-dev check generated edu/course`、`go test -mod=readonly ./...` 和服务入口构建。将示例 ID 换成实际服务。用隔离环境验证租户访问、拒绝路径、工作负载证书和数据库事务，再切换服务。回退时一同恢复工程、SDK 锁、CLI 和部署版本，另行核对数据库变更。
