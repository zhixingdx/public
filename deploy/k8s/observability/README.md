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
