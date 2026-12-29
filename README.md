# Pivot 行业开发 SDK

Go 模块 `github.com/zhixingdx/public` 在同一版本下提供 `api` 的协议与客户端、`pkg` 的公共运行库和 `ent` 的注解与驱动。使用根目录 go.mod 声明的 Go 工具链或更新版本。

在独立项目中添加需要的包。例如使用开发分支的审计客户端。

```sh
go get github.com/zhixingdx/public/api/base/audit/v1@dev
go list -m github.com/zhixingdx/public
```

把源码中的导入路径写成 `github.com/zhixingdx/public/api/base/audit/v1`。执行 `go mod tidy` 后提交项目的 go.mod 和 go.sum，锁定实际解析版本。生产项目请使用已验证的整套版本标签。分支和组件标签按公开仓的提交解析，切换前核对实际选中的版本。

公共 Proto 及依赖锁位于 api 目录。行业服务可使用 InternalService 的 gRPC 客户端，调用仍需受信网络、工作负载证书和对应方法的权限，租户边界由服务端校验。请勿将内部方法暴露为公网 HTTP 接口。

## 创建独立行业服务

使用本仓库 [Releases](https://github.com/zhixingdx/public/releases) 中同一整套版本的 `pivot-dev`。首个带 CLI 的版本发布前，仅有 SDK 可从分支直接使用。组件标签只标记 SDK 快照。整套预发布需要显式选择完整版本，默认安装最新稳定版。根模块支持 v0 和 v1。

先从所选版本下载并检查安装脚本。macOS、Linux 执行 `sh install.sh`，Windows 用 PowerShell 执行 `.\install.ps1`。如需指定版本，把已发布的整套标签作为第一个参数。脚本核对当前平台压缩包的 SHA256SUMS 和程序版本后安装到用户目录。将 `$HOME/.local/bin` 或 `%LOCALAPPDATA%\Pivot\bin` 加入 PATH。支持 amd64 和 arm64。也可以手工校验和解压相同版本的安装包。保留原安装包和工程锁文件以便一起回退。

首次使用需安装 Go 和以下工具。三个协议工具应放在同一目录，使用绝对路径设置 PIVOT_PROTO_BIN，或将该目录加入 PATH。首次生成会按固定版本下载 Kratos 插件和 Buf 依赖，需要访问 Go 模块代理及 Buf Registry。

```sh
export PIVOT_PROTO_BIN="$HOME/.local/pivot/proto"
mkdir -p "$PIVOT_PROTO_BIN"
GOBIN="$PIVOT_PROTO_BIN" go install github.com/bufbuild/buf/cmd/buf@v1.76.0
GOBIN="$PIVOT_PROTO_BIN" go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
GOBIN="$PIVOT_PROTO_BIN" go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2

pivot-dev version
pivot-dev new edu --module example.org/edu
cd edu
pivot-dev init edu/course
pivot-dev doctor
pivot-dev generate edu/course
go mod tidy
pivot-dev check generated edu/course
go build -mod=readonly ./backend/edu/course/cmd/app
```

`new` 创建独立的 go.mod 和 go.sum，锁定 CLI 对应的公开 SDK。请把示例模块换成自己的仓库路径。不要在首次生成前执行 tidy。行业名和服务名使用小写字母开头的字母数字组合。修改 `backend/edu/course/tables` 中的表和注解，再次执行生成。服务首次生成的手写脚手架由项目维护。派生的 Ent、协议、Go 绑定和 Wire 文件随输入一起提交。检查命令也可写成 `pivot-dev generate edu/course --check`。同一项目的命令在模块根目录运行。生成会编译执行项目的表定义，只应在受信项目使用。

升级请同时更新工具和工程中锁定的根模块，在分支中重新生成并复核差异。工具拒绝浮动版本、与 CLI 不符的 SDK、子模块及本地 replace。协议客户端可独立使用，运行行业服务所需的数据库、服务身份和访问授权需在对应环境另行配置。
