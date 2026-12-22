# 工作台本地 OpenIM

先启动中枢的 base-im 和 tenant-web。确认租户网关已经包含同源代理配置，在仓库根目录执行以下命令。

```sh
python3 deploy/docker/openim/start.py
```

脚本启动独立的 Compose 项目，校验 base-im 与 tenant-web 的实际配置挂载，写入本地配置后重启这两个容器。SDK 通过 `/openim/api` 和 `/openim/ws` 访问网关，内部 RPC、存储和管理接口均不发布宿主端口。回调仅允许当前消息 RPC 地址，重建后重新运行启动脚本。

默认允许 shared-approval、shared-task、shared-project 发送同单位员工通知。需要接入邀请时，先由行业部署在宿主登记邀请接口，再使用 `--invitation-service <服务ID>` 启动，仅为指定调用方补充发送及投递核验权限。脚本保留现有授权。更换服务时应同时撤销旧服务在 base-im 的权限。

保留被 Git 忽略的 `.local/secrets.env` 和配套数据卷。请勿把凭据放到浏览器配置。停止服务时在本目录运行 `docker compose --env-file .local/secrets.env down`，保留数据卷。
