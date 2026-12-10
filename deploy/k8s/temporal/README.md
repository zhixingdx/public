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
