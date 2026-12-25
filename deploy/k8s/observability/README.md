# 非生产应用观测

单实例 Grafana otel-lgtm 接收应用通过 OTLP 上报的指标、日志和链路。在 Grafana Explore 中分别选择 Prometheus、Loki 和 Tempo。天翼云现有节点监控继续工作。业务需要配置 OTLP exporter；安装本 Chart 不会自动采集所有 Pod 的标准输出或替业务开启链路埋点。

从仓库根目录使用当前 kubeconfig 安装。默认域名为 `observe.example.com`，首次安装可以用 `--set-string gateway.host=自己的域名` 初始化，并将 DNS 指向网关。

```sh
helm upgrade --install lgtm deploy/k8s/observability -n observability --create-namespace \
  --wait --timeout 15m
```

有默认 StorageClass 的集群会自动供卷。有多个存储类且无默认值时，添加 `--set persistence.storageClass=<已验证支持 RWO 的类名>`。镜像锁定天翼云 linux/amd64 清单，集群需要有相应架构的节点。主分支的独立镜像流水线由该模块的 images.lock 触发。

- Grafana 使用 `admin` 登录。首次密码保存在安装命名空间的 `<release>-grafana` Secret 的 `password` 字段；Grafana 加密密钥在同一 Secret 内。升级复用 Secret。卸载后保留数据卷和 Secret，重新安装沿用原 release 名。永久退役时应同时检查保留卷费用和 Secret 生命周期。
- 集群内部 OTLP/gRPC 使用 `lgtm-otlp.observability.svc:4317`；OTLP/HTTP 使用 `http://lgtm-otlp.observability.svc:4318`。默认信任集群 Pod，NetworkPolicy 需由支持它的网络插件执行。采集端不经过公网。
- 路由默认启用，规则在安装空间的 `<release>-routes` ConfigMap，安装、升级、回滚和卸载均由本空间的 Job 同步同一个 APISIX ID。设置 `gateway.enabled=false` 并升级可删除路由，保留 Grafana 数据。证书继续由 Certimate 管理。完全独立运行可设置 `gateway.managed=false`；已有路由请先关闭并完成一次升级。
- `retentionDays` 默认 30。Prometheus 同时受数据块大小上限约束；Loki 由 compactor 过期删除，Tempo 由后台任务清理。压缩、WAL 和物理删除存在延迟，磁盘写入量大时可查询的指标历史可能短于 30 天。当前 Collector 开启 metrics、logs 和 traces 三条写入链路。
- 默认单个 50 GiB 云盘，Chart 不自动扩容。卷使用率超过 75% 持续五分钟，在 Prometheus 规则中产生告警；外部通知需按环境接入。达到 85% 时 readiness 从 OTLP Service 摘除端点，Grafana 保持可访问。已有长连接及后台压缩仍可写盘。发现高水位应在发送端降采样、限流或适当缩短保留时间。网关停机、卷故障或数据量超过容量时，该非生产配置不提供高可用或完整留存保证。

## 容量监控和通知

默认只监控本实例的 `/data`。达到告警水位持续 5 分钟触发 `ObservabilityVolumeFilling`，按就绪探针 `df -P` 的口径向上取整后达到摘除水位持续 1 分钟触发 `ObservabilityIntakeAtRisk`，连续 5 分钟缺少容量数据触发 `ObservabilityVolumeMetricsMissing`。本机 Prometheus 停止运行时无法发送告警。生产环境应在独立监控系统中检查 LGTM 的 PVC 和服务可用性。

### 使用已有 Prometheus

将[独立容量规则](config/storage-rules.yaml)加入现有 Prometheus 的 `rule_files`，保留原有服务发现、采集鉴权和告警通知链路。规则按数据源分别计算可用比例，保留实例、挂载点、命名空间、PVC 名称或出口等原始标签。多个集群共用监控时，在 `up` 与对应指标上统一携带 `cluster` 标签。

| 数据源 | 采集前提 |
| --- | --- |
| `node` | node_exporter 提供 `node_filesystem_{avail_bytes,size_bytes,files_free,files}`，逐台确认节点根目录、容器和日志所在文件系统均可见。规则排除 tmpfs、overlay 等虚拟文件系统。 |
| `pvc` | 通过已有授权采集 kubelet 的 `kubelet_volume_stats_{available_bytes,capacity_bytes,inodes_free,inodes}`。核对 CSI 驱动支持情况和实有 PVC 清单，尤其是观测、审计队列、网关 etcd、OpenSearch 和 OpenIM 各卷。 |
| `etcd` | 从每个成员采集 `etcd_mvcc_db_total_size_in_bytes` 与 `etcd_server_quota_backend_bytes`，检查后端配额和 PVC 两处水位。 |
| `audit` | 从[审计 Collector](../audit-collector/README.md) 的 `8888/metrics` 采集 `otelcol_exporter_queue_size`、`otelcol_exporter_queue_capacity` 及投递错误计数。队列只统计名称以 `/audit` 结尾的出口。默认 Service 只开放 OTLP，请通过已有受控采集链路访问指标。 |

节点与 PVC 分别检查字节和 inode，etcd 检查剩余配额，审计队列按剩余请求数计算。剩余比例不超过 25% 持续 5 分钟告警，不超过 15% 持续 2 分钟升级为严重。对磁盘、inode 及 etcd 分别按近 24 小时和近 6 小时的线性趋势预测 7 天、24 小时内耗尽，要求至少 80% 的分钟样本，持续 30 分钟、15 分钟才告警。扩容、重建和突发写入会改变趋势。审计入队失败、最终投递失败或天翼云永久丢弃计数在 5 分钟内增加会触发严重告警。

部分失败计数器在第一次出错时才出现。对近 5 分钟首次出现的非零值，规则会检查前一小时是否已存在相同序列。仅当该序列此前不存在、目标 5 分钟前在线且最近 6 分钟至少有 6 个全部成功的 `up` 样本时才补报告警。首次接入、断采和重启期间可能无法判定首笔错误，应同时核对出口和队列。

### 可选的内置采集

仅当内网已有受信的 HTTP 指标入口时，才在环境 values 中填写 `host:port` 数组。每项代表一个独立采集目标，每 30 秒读取 `/metrics`。逐台列举节点或成员，避免对负载均衡地址轮询。默认数组为空，既不外联也不新增 RBAC、主机挂载或指标端口。需要 HTTPS、令牌、动态发现或跨网络时，使用上面的独立规则，保留原有鉴权。

```yaml
monitoring:
  alertmanagerTargets: ["alertmanager.monitoring.svc:9093"]
  targets:
    node: ["node-a.monitoring.svc:9100", "node-b.monitoring.svc:9100"]
    pvc: ["volume-metrics.monitoring.svc:8080"]
    etcd:
      - gateway-etcd-0.gateway-etcd-peers.gateway.svc:2381
      - gateway-etcd-1.gateway-etcd-peers.gateway.svc:2381
      - gateway-etcd-2.gateway-etcd-peers.gateway.svc:2381
    audit: ["audit-metrics.monitoring.svc:8888"]
```

空数组对应的数据源未接入，不能据此判断健康。内置采集使用 `oipivot-node`、`oipivot-pvc`、`oipivot-etcd` 和 `oipivot-audit` 四个 job 名称。目标离线或容量指标缺失持续 5 分钟触发 `OIPivotStorageTargetUnavailable`。已有容量数据但无可用 inode 指标持续 15 分钟触发 `OIPivotStorageInodesMissing`。独立 Prometheus 若使用其他 job 名称，需配置对应的抓取失败和缺失检测。目标从配置移除或部分 PVC 完全不暴露指标时，还需将实际资源清单与采集结果逐项核对。

升级后从 Grafana Explore 查询 `up{job=~"oipivot-.+"}`、`oipivot_storage_free_ratio`、`oipivot_lgtm_volume_used_percent` 和 `ALERTS`。核对所有目标与卷均有样本，并在隔离环境验证 Alertmanager 路由和接收人。未设置 `alertmanagerTargets` 时只有本地告警状态。磁盘高水位时核对写入来源、可用空间和预计耗尽时间，优先扩容或限制非必要写入。审计积压应先恢复出口并核验送达，禁止直接删除队列文件。

从仓库根目录使用 Helm、Python 3、PyYAML 和 promtool 运行离线验证。配置检查需要支持 `scrape_native_histograms` 的 Prometheus 版本。

```sh
python3 -B -m unittest discover -s deploy/k8s/observability/tests
```

## 域名和路由凭证

域名保存在安装空间的 `<release>-access` ConfigMap 的 `data.host`。以本文命令安装后，在 Kubernetes 控制台编辑 **observability → 配置项 → lgtm-access → host**。Grafana 和 APISIX 同步 Job 读取同一个键。修改后执行一次升级，Grafana 会重新读取环境变量，Job 会更新原有路由：

```sh
helm upgrade lgtm deploy/k8s/observability -n observability --reuse-values --wait
```

首次启用入口时若配置不存在，安装钩子才创建它。默认写入 `observe.example.com`，可用 `gateway.host` 指定初值；显式留空时仍从网关规则发现唯一域名。迁移旧版本时用 `--reset-then-reuse-values` 带入已有域名与存储配置。配置创建后，重新传入初值、重置 values、回滚到支持此配置的版本、卸载后在原空间以同一 release 名重装，都会复用已有域名。永久退役时可一并清理保留的访问配置。请在 Helm 升级成功后验证新域名的 DNS 和 Certimate 证书。

同步 Job 只挂载本空间凭证。按以下顺序选择：

1. 指定 `gateway.existingSecret` 时，直接挂载本空间已有 Secret（字段 `admin`）。这是受限安装账号和离线渲染的用法。
2. 否则查找本空间与 `gateway.secret` 同名的 Secret，默认名称为 `apisix-admin-credentials`。
3. 本空间没有时，由 Helm 安装账号读取 `gateway.namespace/gateway.secret`，仅将 `admin` 字段写入本空间的 `<release>-route-admin`。升级时重读来源；轮换后执行升级。采用自动复制时，有权读取这个 Secret 或对应 Helm 发布历史的人也能取得网关 Admin Key。只在受信任的运维空间使用。路由同步 Job 不需要跨空间 RBAC。

若凭证缺失或安装账号收到 Kubernetes 的 `Forbidden`，请让管理员预置本空间 Secret。例如从受保护的本地凭证文件执行：

```sh
kubectl -n observability create secret generic grafana-route-key --from-file=admin=/secure/apisix-admin-key
```

再使用 `--set gateway.existingSecret=grafana-route-key --set-string gateway.host=<观测域名>` 安装。两个覆盖项同时给出时，无需跨空间读取。使用自动发现做部署前校验时，执行 `helm upgrade --install ... --dry-run=server --hide-secret`。
