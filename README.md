# Pivot 行业开发 SDK

Go 模块 `github.com/zhixingdx/public` 在同一版本下提供 `api` 的协议与客户端、`pkg` 的公共运行库和 `ent` 的注解与驱动。使用根目录 go.mod 声明的 Go 工具链或更新版本。

在独立项目中添加需要的包。例如使用开发分支的审计客户端。

```sh
go get github.com/zhixingdx/public/api/base/audit/v1@dev
go list -m github.com/zhixingdx/public
```

把源码中的导入路径写成 `github.com/zhixingdx/public/api/base/audit/v1`。执行 `go mod tidy` 后提交项目的 go.mod 和 go.sum，锁定实际解析版本。生产项目请使用已验证的整套版本标签。分支和组件标签按公开仓的提交解析，切换前核对实际选中的版本。

公共 Proto 及依赖锁位于 api 目录。行业服务可使用 InternalService 的 gRPC 客户端，调用仍需受信网络、工作负载证书和对应方法的权限，租户边界由服务端校验。请勿将内部方法暴露为公网 HTTP 接口。
