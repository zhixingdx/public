# OpenSearch 与 Dashboards

非生产环境使用一个 OpenSearch 节点、一个独立的 Dashboards 实例。两个镜像从公开的天翼云广州仓按 linux/amd64 摘要拉取。数据盘保存索引与安全配置。单节点维护期间搜索会短暂中断。

## 安装

准备 cert-manager、支持 RWO 卷的 StorageClass 和已部署的 APISIX 网关。将域名指向网关，由 Certimate 在网关提供覆盖该域名的证书。以下使用 release 名 `opensearch` 和命名空间 `search`：

```bash
helm upgrade --install opensearch deploy/k8s/opensearch -n search --create-namespace \
  --set-string gateway.host=search.example.com --wait --timeout 15m
```

首次安装指定环境域名；如果集群没有默认 StorageClass，请增加 `--set-string persistence.storageClass=<可用存储类>`。提供 `gateway.host=""` 时，安装器尝试从唯一启用的 `gateway.<域名>` 管理入口推导出 `search.<域名>`。多域名网关需明确选择入口。后续域名保存在本空间的 `opensearch-access` ConfigMap，修改 `data.host` 后用原环境 values 执行 Helm 升级。路由同步 Job 在安装、升级和回滚时更新，关闭 `gateway.enabled` 或卸载会删除本 release 的路由。安装者可读取网关管理凭据时会自动取得凭据；也可指定本空间中含 `admin` 字段的 `gateway.existingSecret`。

域名必须是具体主机名。要交回路由管理权，先保持 `gateway.managed=true` 并以 `gateway.enabled=false` 升级，确认网关已删除路由，再设置 `gateway.managed=false`。

## 登录与业务连接

使用浏览器打开已配置的 HTTPS 域名，未启用飞书时可用 `admin` 登录 Dashboards。管理员口令在首次安装时生成，有权限的运维人员可在本机读取：

```bash
kubectl -n search get secret opensearch-credentials -o jsonpath='{.data.admin-password}' | base64 -d
```

OpenSearch REST API 为集群内的 `https://opensearch.search.svc:9200`。通过管理入口的 Security 配置为业务应用建立独立用户和限于该服务索引前缀的角色，将凭据通过业务 Secret 注入 `data.search.user`、`data.search.password`，并设置 `data.search.addr` 与环境 `prefix`。需要校验证书的客户端使用 `opensearch-node` 中的公开 `ca.crt`；只分发 CA 公钥证书。公网域名的 APISIX 上游是 Dashboards 的 5601 端口。

`opensearch-credentials` 和数据卷配套备份恢复。安装时如发现原数据卷仍在而凭据缺失，Chart 会中止并提示恢复 Secret。已有安全索引的内部密码由 OpenSearch 管理，直接修改 Kubernetes Secret 无法更新安全索引。内部传输及 REST 使用 cert-manager 签发的节点证书；续订后安排搜索节点和 Dashboards 滚动重启，并以已启用证书校验的客户端验证。临时验收索引用完即删；业务搜索投影的保留与重建规则由所属服务管理。

## 飞书单点登录与按人授权

在 AnyCross 的 OIDC 应用登记精确回调 `https://<搜索域名>/auth/openid/login`，启用授权码模式、`client_secret_post`、RS256 和 `openid phone` 范围。将客户端密钥保存在搜索命名空间的现有 Secret，字段为 `client-secret`。以下是环境 values 示例。

```yaml
dashboards:
  oidc:
    enabled: true
    publicOrigin: https://search.example.com
    issuer: https://anycross.feishu.cn/sso/<企业标识>
    clientId: <AnyCross 应用 ID>
    existingSecret: opensearch-oidc
```

启用后浏览器默认使用飞书。更换域名时同步更新访问 ConfigMap、`publicOrigin` 和飞书回调。轮换客户端密钥后滚动重启 Dashboards。集群内 API 保留 Basic，运维可用内部管理员账户管理角色和恢复配置。

OpenSearch 校验签发者、受众及签名，以 ID Token 的 `sub` 识别用户，读取其中的 `phone_number` 作为后端角色。由身份源维护手机号。按人授权前确认其 ID Token 包含该声明。人员名单维护在 OpenSearch 安全索引，独立于 Helm values。以下请求通过集群内 API，由有权管理角色的运维执行。先创建只读访问 Dashboards 的角色，再配置首位用户。其业务索引权限默认为空。

```http
PUT /_plugins/_security/api/roles/feishu_dashboards_reader
{"cluster_permissions":["cluster_composite_ops_ro"],"tenant_permissions":[{"tenant_patterns":["global_tenant"],"allowed_actions":["kibana_all_read"]}],"index_permissions":[]}

PUT /_plugins/_security/api/rolesmapping/feishu_dashboards_reader
{"backend_roles":["<与签发声明完全相同的手机号>"]}
```

后续追加人员使用 `PATCH /_plugins/_security/api/rolesmapping/feishu_dashboards_reader`，请求体为 `[{"op":"add","path":"/backend_roles/-","value":"<新手机号>"}]`。离职或换号时移除旧映射。需要检索业务数据时，单独为该用户授予包含所需索引前缀的只读角色。

**已有数据卷的首次切换。** OpenSearch 只在创建安全索引时读取引导文件。在已有安全索引上，先备份当前安全配置，核对角色映射，特别是演示配置 `own_index.users=["*"]`。移除该通配授权后再启用外部身份。用配置的内部 Issuer 签发短期、仅供本次操作的客户端证书，Subject 为 `CN=<release>-security-admin`。将 `<release>-oidc-bootstrap` 内的 `config.yml` 中 `dashboards_openid` 合并到当前 `config.dynamic.authc`，使用官方 `securityadmin.sh -f <合并后的配置文件> -t config` 更新该配置类型，并校验内部 Basic 和外部 OIDC。操作后清理临时客户端证书、私钥和配置副本。更改 issuer、client ID 或撤销 OIDC 时，同样先更新安全索引内的认证域，再切换 Dashboards。单独执行 Helm 回滚只恢复工作负载。

## 磁盘水位与写入阻塞巡检

在能访问集群内 REST 端点的环境，从仓库根目录执行[只读巡检](../storage_backends.py)。使用已有的只读监控账号，将单行 `用户名:密码` 存在仅执行者可读的文件中。地址中不要包含凭据。客户端校验主机名和证书链，系统已信任证书时可省略 `--ca-file`。

```bash
python3 deploy/k8s/storage_backends.py opensearch \
  --url https://opensearch.search.svc:9200 \
  --ca-file /secure/path/ca.crt --auth-file /secure/path/search-reader
```

脚本仅读取 [集群设置](https://docs.opensearch.org/latest/api-reference/cluster-api/cluster-settings/)、[节点文件系统统计](https://docs.opensearch.org/latest/api-reference/nodes-apis/nodes-stats/) 和[集群及索引阻塞](https://docs.opensearch.org/latest/api-reference/cluster-api/cluster-state/)。按临时配置、持久配置、默认值的顺序核对实际[磁盘水位](https://docs.opensearch.org/2.19/install-and-configure/configuring-opensearch/cluster-settings/)。百分比和小数表示已用比例，字节数表示要求的剩余空间。逐节点逐路径检查，汇总最高占用率、触及的最高水位及写入相关阻塞数。

退出码 0 表示本次读取未见异常。1 表示触及任一水位、磁盘水位检查已关闭，或存在写入、元数据写入、建索引阻塞。先核对节点和数据卷余量、索引增长及分片分配。脚本不删除索引或解除阻塞。2 表示端点、证书、权限或指标不完整，请使用已有的监控入口核实，不能据此认定可写。
