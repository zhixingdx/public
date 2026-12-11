# Web 站点

每个站点使用独立 Helm release，同一命名空间可同时运行不同来源的站点。例如在 dev-web 中安装 web-platform 和 web-tenant-web，分别指定各自的域名。在 test-web、poc-web 中使用该环境的域名和制品目录。每个域名只分配给一个 Web release。

## 部署

在目标命名空间提供 Secret `web-route-admin`，键名为 `admin`。只有路由同步 Job 挂载它。DNS 指向 APISIX，入口 HTTPS 证书沿用网关现有的外部管理方式。将以下内容存入环境自有的 values 文件，使用已发布的镜像摘要或 S3 版本目录。

```yaml
# platform.yaml
hosts: [platform.dev.example.com]
mode: s3
s3:
  originHost: static-bucket.s3.example.com
  prefix: oipivot/web/platform/dev
```

```yaml
# tenant.yaml
hosts: [dev.example.com]
mode: nginx
nginx:
  image: registry.example.com/team/web-tenant-web:dev
```

```sh
helm upgrade --install web-platform deploy/k8s/web -n dev-web -f platform.yaml --wait
helm upgrade --install web-tenant-web deploy/k8s/web -n dev-web -f tenant.yaml --wait
```

S3 使用桶的虚拟主机域名、HTTPS 和匿名可读的公开对象。工具校验回源证书。若网关只信任内部 CA，在环境 values 的 `s3.caCertificate` 中填入回源证书链受信任的 PEM 根证书，或在命令中传 `--set-file s3.caCertificate=trusted-root.pem`。使用环境的信任库取得该公开证书。平台和租户的制品目录分别为 `oipivot/web/platform/<tag>` 和 `oipivot/web/tenant-web/<tag>`，与 Web 发布流水线一致。

从已上线的 Nginx 切到 S3 时，保留原镜像配置，先用 `mode: s3` 和 `nginx.keepWarm: true` 升级。验证首页、深链接、JS 和部署配置后，将 `nginx.keepWarm` 设为 false 再升级，Helm 即回收 Nginx Pod 和 Service。恢复 Nginx 时使用原镜像摘要并以 `--wait` 升级，或回滚到原 Nginx 修订。

## 路由与验收

工具模板 `web-s3` 读取 `hosts`、`originHost`、`prefix` 三个参数。S3 模式直接从网关转发到目标桶，Nginx 模式使用当前命名空间的 Service DNS。路由 ID 固定为 `<namespace>.<release>`，随安装、升级和回滚同步，卸载时删除。切换来源会更新同一条路由。

GET 和 HEAD 可读取首页、部署 JSON 和静态文件。以文件扩展名结尾的路径和 `/assets/` 下的路径按原路径读取，缺失资源返回源站错误。其余页面路径读取 `index.html`。网关为 `/api`、`/apisix` 和 `/.well-known` 保留独立入口。S3 回源剥离浏览器会话和查询参数，以 inline 方式提供页面。

验证时从公网域名打开首页及深链接，对比首页引用的 JS/CSS 与对应源站文件内容。Nginx 可用 `nginx.env` 配置同域 `/env.json`；S3 使用项目 `html-modes.json` 生成的入口，默认文件为所选环境的 `index.html`。租户还会加载模块清单及版本表。租户启动依赖 Base 提供 `/api/base/tenant/portal/realm/current` 和 `/api/base/user/portal/id/create`。这两个地址返回网关 404 时，应检查该环境的 Base 路由与 Realm 配置。
