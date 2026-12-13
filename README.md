# OIPivot 行业开发 SDK

正式标签提供根模块 `github.com/zhixingdx/public`，包括协议与绑定 `api`、运行时 `pkg`、Ent 注解与驱动 `ent`。同标签的 [Release](https://github.com/zhixingdx/public/releases) 提供开发工具 `oip-dev`。选择一个已有完整附件的正式标签，在对应检出目录运行安装命令。`SDK_VERSION` 依次记录版本和来源提交。

## 安装业务开发工具

macOS 与 Linux 支持 amd64、arm64。安装前可通过 `OIP_DEV_BIN_DIR` 指定项目专用目录。

```sh
version=$(head -n 1 SDK_VERSION)
sh install.sh "$version"
export PATH="$HOME/.local/bin:$PATH"
oip-dev version
```

Windows 支持 x64、ARM64。在 PowerShell 中运行以下命令。

```powershell
$version = Get-Content SDK_VERSION -First 1
.\install.ps1 -Version $version
$env:Path += ";$env:LOCALAPPDATA\OIPivot\bin"
oip-dev version
```

安装程序先核对压缩包 SHA256，再检查 CLI 自报版本。离线安装时，把目标平台的压缩包和同版本的 `SHA256SUMS` 放在同一目录，将 `OIP_DEV_ASSET_DIR` 设为该目录的绝对路径。Go 模块和 Buf 依赖需另外准备缓存。

## 新建行业项目

需要 Go 1.26、Make、Node.js 24 和 npm。在父目录运行以下命令，使用已安装的正式版 CLI 锁定同版本 SDK。省略 `--compose` 可跳过前端部署示例。

```sh
oip-dev new edu --module github.com/zhixingdx/edu --compose
cd edu
make tools
make new SERVICE=course
```

`make tools` 按 go.mod 中的 SDK 版本安装项目专用的 `.local/bin/oip-dev` 并执行 npm ci。将 go.mod、go.sum、frontend/package.json 和 frontend/package-lock.json 一起提交。恢复旧版本时还原依赖锁和生成结果，再执行 `make tools`。

`make new SERVICE=course` 调用 `oip-dev init edu/course`。在 `backend/course/tables/` 添加业务表，维护 config.yaml 中的端口、权限和审计。已有服务或协议不会被覆盖。

```sh
make generate SERVICE=course
make verify
make e2e
```

`make verify` 检查依赖、模块登记和各服务的生成结果，再执行测试与构建。也可单独运行 `make test` 或 `make build`。`make e2e` 从临时本地 HTTP 端口验证构建的页面及联邦入口。

`make watch` 前台运行 Vite。`make dev` 默认执行 watch，有 compose.yaml 时在后台启动本地前端并等待就绪。使用 Compose 时通过 `make logs` 和 `make down` 查看日志与停止项目。

生成器使用项目锁定的公共协议，将行业协议写入 `backend/api/course/v1`。服务名为 `edu-course`，HTTP 前缀为 `/api/edu/course`。服务目录下的生成和测试入口转发至根 Makefile。

## 核对生成结果

在项目根目录用 `make doctor` 检查 CLI 与 SDK 是否一致，并验证 Go、Wire 与协议工具。首次检查可从 Go 模块代理下载工具。服务目标 `gen`、`api`、`wire` 分别生成表及绑定、只生成绑定、只执行依赖装配，`generate` 完成生成与装配。

```sh
make check-generated SERVICE=course
make check-generated SERVICE=course SOURCE=head
./.local/bin/oip-dev check generated course --json
```

默认核对工作区的 backend、go.mod 和 go.sum，包括新建但未跟踪的文件。指定 head 读取已提交输入。检查在临时副本生成两轮并编译，发现差异时以非零状态退出。JSON 中的 changes 显示第一轮相对输入的增删改，drift 显示两轮之间的变化。

## 行业前端

同版 Release 的 `oip-dev-web.tgz` 是编译后的项目本地 npm 工具。新项目自动锁定它、Vite 和联邦插件。已有前端可在 package.json 的 devDependencies 中指定同版附件 URL 并安装，随后运行 `oip-dev web init`。默认从 frontend 目录加载包，可指定 `oip-dev web --dir frontend/tenant-web check`。

```sh
./.local/bin/oip-dev web module edu-workspace --path '/workspace/edu/*'
./.local/bin/oip-dev web check
./.local/bin/oip-dev web build edu-workspace
./.local/bin/oip-dev web build
```

完整构建生成 dist/modules.json。先部署版本目录再切换登记，回退时恢复原登记与对应版本。详细配置见安装包 README。
