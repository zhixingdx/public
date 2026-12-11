# 内网 OpenIM

每个环境在独立命名空间安装一套服务，例如 `dev-openim`。服务端、独立 MongoDB、Kafka 和 etcd 均使用固定摘要。单副本有状态组件面向非生产环境，分别使用 10Gi 持久卷。Kafka 单分区按 7 天或 512MiB 清理，OpenIM 聊天记录和文件过期时间沿用该版本配置。API 和 WebSocket 使用 ClusterIP，base-im 负责与管理 API 对接。

```yaml
environment: dev
baseNamespace: dev-base
storageClass: your-storage-class
redis: {address: redis.example.internal:6379, db: 4}
objectStore: {endpoint: https://s3.example.internal, bucket: dev-example-com}
```

在对应的 OpenIM 命名空间预置 `openim-credentials`，或通过 `existingSecret` 指定已有 Secret。首次部署生成独立随机的 `mongoAdminPassword`、`mongoPassword`、`imSecret`。另提供该环境的 `redisPassword`、`accessKeyID`、`secretAccessKey`。应用以只限环境库的 MongoDB 用户运行。升级沿用这些 Secret；MongoDB 已有数据卷时，轮换密码需同步更新数据库用户。对象存储凭据只授权当前环境的桶。

```sh
helm upgrade --install openim deploy/k8s/openim -n dev-openim --create-namespace -f values.dev.yaml --wait
```

base Chart 中配置 `services.im.moderationNamespace: dev-openim`，通过 `services.im.config.extra.openim` 设置 `apiAddress: http://openim-api.dev-openim.svc:10002`、`env: dev` 和 `adminUserID: imAdmin`。把同一份 `imSecret` 作为 `extra.openim.secret` 写入 base-im 的运行 Secret。启用 `extra.im_moderation`，监听 `0.0.0.0:13018` 并填写部署方实际 Pod 网段。发送前、群发前和修改前的审核失败会阻断操作。Chart 声明的 NetworkPolicy 将回调端口的来源限定为 OpenIM 消息 RPC Pod。该限制依赖集群网络插件执行策略，普通 ClusterIP 和命名空间本身不提供来源隔离。

每个环境拥有自己的 MongoDB 库、Kafka 主题与消费组、etcd 服务发现目录和 Redis 缓存频道。共享单机 Redis 时还需分别分配逻辑库，例如 dev/test/poc 的 OpenIM 使用 4/9/14。对客户端开放 WebSocket 需由部署方另外配置授权入口。
