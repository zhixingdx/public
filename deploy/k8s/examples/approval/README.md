# 审批到工作流的双向 TLS

以下配置叠加到已有环境，覆盖 `shared-approval` 到 `base-workflow` 的 gRPC 连接。两种方案选一种。示例使用 release `base`、`shared` 和命名空间 `dev-base`、`dev-shared`。替换镜像、域名、集群域和环境标识时同步修改 Service 与策略中的选择器。审批与工作流须使用同一 Temporal 地址和命名空间，示例为 `dev-base`。

| 适用环境 | Base 配置 | Shared 配置 | 审批连接 |
| --- | --- | --- | --- |
| 工作流所有客户端及审批其他 gRPC 依赖均已启用 mTLS | [main-base.yaml](main-base.yaml) | [main-shared.yaml](main-shared.yaml) | 原有 `base-workflow:10010` |
| 其他服务还需明文访问工作流 | [mixed-base.yaml](mixed-base.yaml) 和下述网络配置 | [mixed-shared.yaml](mixed-shared.yaml) | 内网 `base-workflow-approval:13010` |

## 证书和调用权限

两种方案都要在 Base 的 `services.workflow.config.extra.approvalSPIFFEID` 填写本环境审批工作负载的完整 SPIFFE URI。工作流严格比对 mTLS 客户端证书中的 URI，包括信任域、命名空间和服务账号。未配置或不匹配时，工作流拒绝审批调用。其他服务的调用授权保持不变。

1. 通过现有证书分发流程，在两个服务各自的运行 Secret 中提供 `tls.crt`、`tls.key` 和用于验证对端的 `ca.crt`。工作流服务端证书的 DNS SAN 包含 `base-workflow`。审批客户端证书的唯一 SPIFFE URI 对应 `shared-approval`，例如 `spiffe://cluster.local/ns/dev-shared/sa/shared-approval`。两端各用自己的工作负载私钥。
2. Shared 已只读挂载 `shared-approval-runtime` 到 `/run/service-secret`。Base 用 `secretMounts` 将同一份 `base-workflow-runtime` 另挂到该目录，保留 `/run/base-secret` 和原配置文件。自定义 `existingSecret` 时同步更改 `secretMounts.service-secret`。检查后加载的 `zz-90-secret.yaml` 是否覆盖连接配置。更换证书后滚动重启相应服务。
3. 如果工作流启用了 `services.workflow.config.extra.runtimeCallers`，将 `shared-approval` 加入原名单。例如沿用[任务配置](../task-base-values.yaml)时，合并为 `[base-knowledge, shared-task, shared-approval]`。Helm 会整体替换数组，主端口示例的 `extraIngress` 也需与现有授权合并。审批其他依赖的网络授权、通知和来源配置按[审批服务说明](../../../../backend/shared/approval/README.md)单独核对。

主端口方案使用 `server.grpc.mtls` 和全局 `grpcClientTLS`。按各依赖的证书填写 `serverNames`。若只有审批到工作流一条连接需启用 mTLS，可将全局客户端配置换成混合示例中的 `extra.workflowTLS`，保留已启用 mTLS 的目标端口。专用配置优先于全局配置。

## 混合环境的网络配置

1. 先在交付流程中对 Base 渲染结果的 `NetworkPolicy/base-workflow` 应用 [JSON Patch](mixed-policy.patch.yaml)，并确认集群网络插件执行该策略。默认首条规则放行同命名空间所有端口，补丁将其收紧至 TCP 10010 和 11010，再只允许 `dev-shared` 的审批 Pod 访问 TCP 13010。确认其他策略和 `extraIngress` 没有另行放开 13010。每次发布和回滚都要保留补丁，直接叠加一张新策略无法收紧已有规则。
2. 策略生效后再启用 `extra.approvalGRPC` 并交付独立 [ClusterIP Service](mixed-service.yaml)。保留工作流原有 Service，其他服务继续访问 10010。不要把专用端口加入网关、NodePort 或外部负载均衡器。若交付流程无法保留补丁，先不要启用专用端口。
3. 确认工作流就绪后，审批的 `services.base-workflow` 指向新 Service，证书校验名仍为 `base-workflow`。验证审批发起、办理与终审，确认普通任务仍走原端口。退回主端口前先验证该端口已启用 mTLS，切换审批连接并停掉专用监听后再撤下独立 Service 和相应授权。

## 本地检查

在仓库根目录执行。需要 Helm、Python 和 PyYAML，安装 kubectl 后还会执行离线 `kubectl patch --local`，验证与任务服务并存的策略。以下命令不连接集群。

```sh
python3 -B -m unittest discover -s deploy/k8s/shared/tests -p test_approval_tls.py -v
```
