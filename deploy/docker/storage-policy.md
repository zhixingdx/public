# Docker 存储策略

容器日志轮转只限制标准输出和错误输出。数据库卷、对象卷、文件处理临时盘和备份要分别规划空间，并监控剩余容量、inode 和增长速度。

以下示例都从部署包的 `base/` 目录执行。保持原 Compose 项目名及环境文件，按需保留原有的租户、域名等叠加文件。选配文件需在每次 `docker compose up` 时继续追加。默认的 `start.sh` 不加载这些选配，重新运行可能让相关容器回到默认配置。变更前先检查 `config`，在维护窗口重建受影响的容器，单纯重启不会更新配置。

## MySQL 二进制日志

默认编排沿用实例的保留策略。仅对可缩短恢复窗口的环境，选择一个文件同时覆盖 `mysql` 和 `identity-mysql`。

| 环境 | 追加文件 | `binlog_expire_logs_seconds` |
| --- | --- | --- |
| 本地开发 | [compose.binlog.dev.yaml](base/compose.binlog.dev.yaml) | 259200（3 天） |
| 测试 | [compose.binlog.test.yaml](base/compose.binlog.test.yaml) | 604800（7 天） |

**先核实可用备份、按时间点恢复窗口、复制延迟和增量订阅进度。** 过期日志可能在启动或刷新日志时清除。移除选配并重建只能恢复原参数，无法找回已清除的日志。需要更长窗口的环境保留原配置。已有自定义 `command` 时需合并全部启动参数，不能直接覆盖。详见 [MySQL 8.4 二进制日志选项](https://dev.mysql.com/doc/refman/8.4/en/replication-options-binary-log.html)。

以本地开发为例，先检查配置，再按上面的条件决定是否执行 `up`。

```sh
docker compose --env-file .env.local -f compose.yaml -f compose.binlog.dev.yaml config --no-env-resolution --quiet
docker compose --env-file .env.local -f compose.yaml -f compose.binlog.dev.yaml up -d --no-deps --wait mysql identity-mysql
```

在变更前后检查两库实际参数。启用二进制日志和自动清除时，前两列均为 1。第三列表示时间阈值，无法据此限制总字节数。高写入期仍要预留空间。

```sh
for service in mysql identity-mysql; do
  echo "$service"
  docker compose --env-file .env.local -f compose.yaml exec -T "$service" sh -ec '
    MYSQL_PWD="$(cat /run/db-root)" exec mysql -uroot -e "SELECT @@log_bin, @@binlog_expire_logs_auto_purge, @@binlog_expire_logs_seconds"
  '
done
```

## 对象存储

### 部署包的 MinIO

`object-bucket` 仅在新建 `platform-files` 时设置 `tenants/temp/` 7 天、`video-compose/` 2 天的对象过期规则。已有桶只读核查，不覆盖其生命周期和访问策略。

默认固定镜像的未完成分片由 MinIO 实例统一回收，实测默认阈值 24 小时、扫描间隔 6 小时。扫描异步执行。该镜像单独导入 `AbortIncompleteMultipartUpload` 会报错，和对象过期条件一起导入可能成功却在回读时丢失这个动作。因此保留更短的默认阈值，不更改实例上其他桶。初始化时若未读到预期值或发现环境变量覆盖，日志会提示核对，不自动改配置。

使用临时客户端只读检查运行中的 `object-store`。以 `MINIO_API_STALE_UPLOADS_*` 环境覆盖值优先，检查实际清理阈值和扫描间隔，再核对临时前缀。变更过临时目录、自有桶或试验镜像时须按实际路径和版本确认。

```sh
docker compose --env-file .env.local -f compose.yaml run --rm --no-deps --entrypoint sh object-bucket -ec '
  mc alias set local http://object-store:9000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null
  mc admin config get local api | tr " " "\n" | grep -E "^(MINIO_API_STALE_UPLOADS_|stale_uploads_)"
  mc ilm rule export local/platform-files
'
```

### 支持分片生命周期动作的 S3 新桶

仅在支持该动作的新桶，把[分片清理示例](s3-incomplete-uploads.example.json)中的规则合入生命周期的 `Rules` 数组。它只中止发起满 7 天仍未完成的分片上传，保留已完成对象。回读确认动作、天数和范围均保留。已有桶只查不改，因为新增规则也会影响先前发起的上传。详见 [S3 未完成分片清理说明](https://docs.aws.amazon.com/AmazonS3/latest/userguide/mpu-abort-incomplete-mpu-lifecycle-config.html)。

## 文件处理临时盘

[compose.workspace.yaml](base/compose.workspace.yaml) 将各服务的宿主机专属目录绑定到容器 `/tmp`。默认部署不启用。使用与系统盘、数据库卷隔离的文件系统，在 Docker 宿主机设定项目专用绝对路径。先确认已挂载目标磁盘，设置各目录的字节和 inode 配额，再启用编排。绑定目录本身不会设置配额。

在工作目录下为以下六个服务分别创建同名子目录。当前镜像使用 `65532:65532`，给对应用户读写和进入权限，建议目录权限 `0700`。启用用户命名空间或无根模式时按实际 UID/GID 映射设置。编排禁止自动创建缺失的目录。若显式设置 `TMPDIR` 或 Artifact、Analysis 的 `extra.temporaryDirectory`，需指向该挂载内的路径。

| 子目录 | 主要临时文件 |
| --- | --- |
| `base-artifact` | 媒体、文档源文件、转换中间文件和产物 |
| `base-device` | MP4 文件 |
| `base-static` | 远程转存分片缓冲 |
| `base-analysis` | 压缩分析输出 |
| `base-knowledge` | PDF 处理目录 |
| `shared-resource` | 目录下载 ZIP |

按单任务输入、中间文件和输出的峰值总和乘以并发数，再预留失败重试、残留文件和系统开销。多实例共享磁盘时合计各实例预算。例如 Static 默认 8 个并发任务、每任务 3 个 32 MiB 分片，仅分片缓冲就可能达到 768 MiB。Artifact 默认 8 个并发活动，1 GiB 的最低可用空间检查无法为并发任务预留容量。

```sh
export OIPIVOT_WORK_DIR=/srv/oipivot-work
docker compose --env-file .env.local -f compose.yaml -f compose.workspace.yaml --profile extended config --no-env-resolution --quiet
```

在原启动命令中追加 `-f compose.workspace.yaml`，仅重建已启用且完成初始化的服务。用 `docker inspect` 核实每个容器的 `/tmp` 挂载源和读写状态。切换或回退前先停止接收任务并等待在途任务结束。异常退出可能遗留临时文件，容器重建也会保留宿主机文件。编排不自动删除，排查时先确认没有活动任务或重试依赖。
