# Temporal

平台及业务 Worker 在集群内通过 gRPC 使用 Temporal。按下列 release 名和命名空间安装时，地址为 `temporal-frontend.temporal.svc:7233`，业务 Namespace 为 `default`。工作流管理使用平台已有入口。Chart 运行 frontend、history、matching、worker，管理工具镜像只供建表、Namespace 初始化和 Helm 测试使用。

## 首次安装

1. 准备可从 Pod 私网访问的 MySQL 8 数据库，使用管理员创建 `temporal`、`temporal_visibility` 两个 utf8mb4 库，以及仅有这两个库权限的 `temporal` 账号。该账号需要执行建表和索引迁移。确认可以用此账号分别连接两个库。
2. 在目标命名空间创建数据库 Secret。以下命令使用已设置的目标 kubeconfig；密码文件只包含专用账号的密码，无尾随换行。
3. 将两个 SQL store 指向数据库的实际私网地址。Chart 包含固定版本的上游依赖，安装时直接使用仓内目录。

```bash
kubectl create namespace temporal
kubectl -n temporal create secret generic temporal-db --from-file=password=/secure/path/temporal-password
DB_ADDR='mysql.example.internal:3306'
STORES=temporal.server.config.persistence.datastores
helm upgrade --install temporal deploy/k8s/temporal -n temporal \
  --set-string "$STORES.default.sql.connectAddr=$DB_ADDR,$STORES.visibility.sql.connectAddr=$DB_ADDR" \
  --wait --timeout 15m
helm test temporal -n temporal --logs
```

生产环境通过环境专属 values 文件复用数据库地址、连接池和副本数。数据库密码由 Secret 注入，root 只用于数据库准备。升级前备份两个数据库；Helm 回滚不会回退已迁移的 SQL schema。

## 历史数据

首次安装会创建业务 Namespace `default`，已关闭的工作流执行历史和可见性记录保留 30 天。运行中的工作流、大量短期任务和数据库备份仍会占用容量，需要监控数据库磁盘与增长趋势。新增业务 Namespace 时也要显式设置保留期。

上游初始化 Job 遇到已有 Namespace 时沿用其设置。接入已有数据库或修改保留期时，通过平台或 Temporal CLI 更新并回读：

```bash
kubectl -n temporal port-forward svc/temporal-frontend 17233:7233
# 在另一终端执行
temporal operator namespace update --address localhost:17233 --namespace default --retention 30d
temporal operator namespace describe --address localhost:17233 --namespace default
```

## 只读核对实际保留期

在已安装 Temporal CLI、能访问目标 gRPC 端点的环境，从仓库根目录运行[只读巡检](../storage_backends.py)。沿用当前 CLI 的认证和 TLS 配置，使用有权查看该 Namespace 的现有身份。已建立上述端口转发时将地址换为 `localhost:17233`。

```bash
python3 deploy/k8s/storage_backends.py temporal \
  --address temporal-frontend.temporal.svc:7233 --namespace default --retention-days 30
```

按实际部署为每个业务 Namespace 分别传入预期天数。脚本仅调用 `temporal operator namespace describe`，核对注册状态和已关闭工作流的实际历史保留期。退出码 0 表示符合预期，1 表示实际值与预期有差异，2 表示无法核实。遇到差异先检查目标环境、Namespace 和既有保留要求。脚本不修改配置，也不替代对 MySQL 历史库和可见性库的容量监控。
