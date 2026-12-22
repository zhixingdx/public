# 业务审计 Collector

每个 release 接收一个业务项目、一个逻辑目的地的 OTLP/gRPC 审计事件。默认通过集群内 Service `lgtm-otlp.observability.svc:4317` 投递完整的合规审计事件，Loki 保留期由 observability 配置，默认 30 天。天翼云 LTS 可作为另一个出口。两者均保留业务正文、索引、Trace ID 与 Span ID。Grafana 的日志读取者可见审计正文，业务租户的授权入口由 base-audit 和 IAM 管理。当前 base-audit 的云查询支持 LTS，LGTM 事件可通过 Grafana Explore 或 Loki API 查询。

## 安装到 Kubernetes

准备 cert-manager、Linux/amd64 节点、可挂载 RWO 卷的 StorageClass 和已运行的 [LGTM 服务](../observability/README.md)。按环境维护一份 values；若集群有默认 StorageClass，可省略存储类。以下示例使用 Helm 发行名 `audit-collector`、命名空间 `audit`。

```yaml
audit: {project: example-project, destination: general-30d}
persistence: {storageClass: "<集群的 StorageClass>"}
```

```bash
helm upgrade --install audit-collector deploy/k8s/audit-collector -n audit --create-namespace -f audit-values.yaml --wait
kubectl -n audit get statefulset,pod,pvc,certificate
```

需要其他集群内 LGTM 时设置 `lgtm.endpoint`。集群内 gRPC 使用 Service 网络传输，应将该网络置于审计数据的可信边界内。base-audit 连接 Collector 时使用专用 mTLS。Collector 将校验通过的整批数据写入队列，默认申请 20 GiB 卷，队列大小上限为 8 GiB。可用 `persistence.existingClaim` 挂载同一命名空间中的已有专用 RWO 卷。

默认 LGTM 模式下，审计 Collector 收到集群内 OTLP 入口的成功响应后，会从自己的持久队列移除该批事件。从入口接收到写入 Loki 由 LGTM 负责。若 LGTM Pod 或其中的 OpenTelemetry Collector 进程异常退出，仍在内存中等待写入 Loki 的事件可能丢失。审计 Collector 自身重启时会从原队列卷继续处理待投递事件。

升级复用同一环境文件和队列卷。切换出口、项目或目的地前先暂停生产者，等待队列与正在发送的请求归零，并确认旧出口能查回最后一条事件。每种目标使用独立的队列目录。卸载后卷中的队列数据会保留。

在 Grafana Explore 选择 Loki，使用 `{service_name="example-service"} | json | eventID="示例事件ID"` 查询单条事件。比对项目、租户、Trace ID 及正文中的变更前后值即可验证投递内容。

## 接入 base-audit

在 base-audit 的部署配置中指定同一个业务项目及目的地，并将 Secret `audit-collector-client` 只读挂载到 `/run/audit/otlp`。生产者与 Collector 分属不同命名空间时，通过部署环境的凭据分发机制向 base-audit 单独交付客户端证书、私钥和 CA。服务端密钥保存在 Collector 命名空间。

```yaml
extra:
  producer: {project: example-project}
  audit:
    defaultDestination: general-30d
    destinations:
      general-30d:
        endpoint: audit-collector.audit.svc:4317
        serverName: audit-collector.audit.svc
        timeoutSeconds: 10
        caFile: /run/audit/otlp/ca.crt
        certFile: /run/audit/otlp/tls.crt
        keyFile: /run/audit/otlp/tls.key
```

cert-manager 签发并续订内部传输证书。更新 TLS Secret 后滚动重启 Collector 和使用该证书的 base-audit，以加载最新密钥对。

## 天翼云 LTS 配置与验证

将以下配置合入环境 values。日志项目需要提前创建。上报地址、资源池编码、日志项目 ID 均从目标区域取得。

```yaml
output: ctyun
audit: {project: example-project, destination: general-90d}
lts:
  endpoint: https://lts-huabei2.cnsp-internal.ctyun.cn
  region: "<资源池编码>"
  logProject: "<日志项目 ID>"
  topic: business-audit
  retentionDays: 90
```

将含 `access_key` 和 `secret_key` 的 JSON 作为同命名空间的 Secret 交付。例如初次部署已存在的命名空间可执行以下命令。

```bash
kubectl -n audit create secret generic audit-lts --from-file=credentials.json=/secure/path/credentials.json
```

天翼云专用用户需要查询及创建日志单元，并可使用自己的 AK/SK 获取上报临时凭证。nonprod 使用的 IAM 动作为 `ctlts:inst:listUnit`、`ctlts:inst:createUnit`、`ctiam:credential:getToken`。更新同一个 Secret 中的完整凭据文件可轮换密钥。LGTM 模式仅挂载传输证书和队列卷。

按名称初始化时，Collector 会在指定父项目内查询单元，缺少时创建并回读保留期。LTS 默认配置保留 90 天，已有单元保留期冲突时启动失败。如果当前用户按名称列举返回空，可在目标日志项目的「单元详情」核对单元 ID、原始名称与保留期，设置 `lts.unitCode: "<单元 ID>"`。此时 Collector 直接投递至指定单元，保留期由云侧管理。

主题创建与字段索引是两个独立操作。首次接入请在新日志单元检查字段索引，为下列 base-audit 业务检索字段建立精确文本索引，并为按事件排查加入 `event_id`。保留已有自定义字段和全文检索设置。在天翼云控制台选择日志单元，打开「设置 → 查询配置 → JSON 样例解析」，可一次添加以下文本字段。

```json
{
  "project_id": "example", "tenant_id": "example", "event_id": "example",
  "biz_service": "example", "biz_action": "example", "biz_id": "example",
  "actor_id": "example", "category": "example", "capture_mode": "example",
  "trace_id": "example", "client_id": "example", "realm": "example",
  "channel": "example", "source_environment": "example"
}
```

索引生效后，通过 base-audit 写入一条新事件，并在 LTS 按项目、租户和事件 ID 查回。Collector 的成功投递指标表明云侧已接收，字段可检索性需要在 LTS 单独验证。

通过 Pod 端口转发访问 `8888/metrics` 查看队列和云投递指标。验收时还应确认 Pod 重启后 PVC、日志单元 ID 及保留期一致。天翼云投递成功看 `oipivot_audit_ctyun_delivered_records`，丢弃看 `oipivot_audit_ctyun_dropped_records`。原生 sent 指标可能包含已处理的永久拒绝。
