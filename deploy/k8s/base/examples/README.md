# 员工订阅采购、店铺收款和存储菜单权限

[普通租户 IAM 示例](tenant-console-menus.yaml)只定义菜单。首次安装且操作表和策略表都为空时，在 [Base 安装命令](../README.md#安装和升级)的环境 values 后追加 `-f deploy/k8s/base/examples/tenant-console-menus.yaml`。Helm 对列表整体替换，已有 `syncRBAC.policies.data` 时先合并要保留的菜单。示例不创建员工、角色或授权。已有 IAM 直接按下文增补。

## 列出员工操作

在仓库根目录执行以下命令，从 [Web 菜单与操作清单](../../../docker/tenant-web/menus.sql) 输出菜单、级别、策略名、完整 RPC 和操作标题。同名策略下的操作会一起授权，分配前核对整个策略。

```sh
awk -F"'" '
  $2 ~ /^(base-static-usage|base-subscription-overview|shared-ai-models|shared-ai-agents|project-settings|personal-subscription|shared-catalog|shared-catalog-scope|shared-inventory-items|shared-inventory|shared-trade|trade-finance|payment-partner)$/ &&
  $4 ~ /^(read|write|manage|calibrate|storage)$/ && $6 ~ /^\/api\./ {
    split($6, rpc, "/")
    policy = $2 "-" $4
    if ($2 == "shared-ai-agents" && rpc[3] !~ /^(ListAgentGrants|UpsertAgentGrant)$/) next
    if ($2 !~ /^(base-subscription-overview|base-static-usage|shared-catalog-scope|shared-inventory-items)$/) policy = policy "-" rpc[3]
    print $2 "\t" $4 "\t" policy "\t" $6 "\t" $8
  }
' deploy/docker/tenant-web/menus.sql
```

| 员工入口 | 按岗位选择 |
| --- | --- |
| 存储服务 `base-static-usage` | `read` 查看用量与规则，`write` 修改限额、签发素材和转存，`calibrate` 手动核对，`storage` 单独授予配置自有桶的管理员。同一级别的操作一起授权。 |
| 服务概览 `base-subscription-overview` | 已登录员工可通过 [`CurrentTerm`](../../../../backend/base/subscription/README.md) 读取本单位期限，免操作权限校验。查看资源包另需 `ListResourcePacks`。 |
| 订阅采购 `personal-subscription` | 买方选购、报价、下单、付款及售后按操作分配。续期复用采购流程。 |
| 模型管理 `shared-ai-models` | 读取余额需 `MyCreditBalance`，翻译测试单独授予 `TranslateText`。按职责授予模型配置、凭据轮换、归档、恢复、发布、试用或平台资源消费明细。 |
| 智能体管理 `shared-ai-agents` | 查询和维护业务授权分别为 `ListAgentGrants`、`UpsertAgentGrant`。上方命令仅列出这两项。 |
| 项目管理 `project-settings` | 使用 `ListProgressAgents` 查询进展起草可选智能体，实际起草仍核验项目业务权限。 |
| 智能体广场 `personal-agents` | 个人菜单按员工会话与上架可见范围访问。成员另用成员站 Portal。 |
| 商品目录 `shared-catalog` | 官方店套餐草稿需 `ListShopSubscriptionPlans`、`SaveSubscriptionDraft`。门店整款选版依次使用 `ListSelectableProductVersions`、`PreviewShopProductChange`、`ApplyShopProductChange`。复售另授 `ResumeShopProduct`。上传按对应草稿权限核验。主体核准、销方绑定、发布、定价和上下架分别按职责授予。店铺授权管理员另需 `ListShopGrants`、`SetShopGrant` |
| 库存品查询 `shared-inventory-items` | 无页面。`shared-inventory-items-read` 仅授 `ListStockItems`，可用于目录挑选实物对应的品号，不开放库点和数量信息。 |
| 库存管理 `shared-inventory` | 登记或启停库存品用 `SaveStockItem`。按 `ListSupplyOptions` 选择店铺网点后开仓，另授 `CreateStockLocation`。`ListGrantLocations`、`ListStockGrants` 和 `SaveStockGrant` 独立管理库点授权。查询本人库点、配置、查供货关系与配置供货分别授 `ListStockLocations`、`SaveStockLocation`、`ListSupplyBindings`、`SaveSupplyBinding`，还须满足库点与目录授权。 |
| 本人店铺和原单范围 `shared-catalog-scope` | 无页面。办理销售、复核、收款配置或店铺财务时，须给租户和对应员工角色授予 `shared-catalog-scope-read`，仅含 `ListMyShopScopes`。无需开通商品目录管理页面。商户总账另行授权 |
| 收款管理 `payment-partner` | 查看商户与进度用 `ListMyPartners`。微信进件另授 `RefreshPartnerApplication`、`UploadPartnerImage`、`SubmitPartnerApplication`。支付宝授权另授 `StartAlipayAuthorization`、`RefreshAlipayAuthorization`。申请解约用 `RequestPartnerExit`。查看和调整商户单人退款限额分别授予 `GetRefundLimit`、`SetRefundLimit`。商户总账授权管理员另需 `GetMerchantGrant`、`SetMerchantGrant` |
| 销售订单 `shared-trade` | 启停交易用 `GetShopGate`、`SetShopGate`。按支付方式查看与绑定店铺商户用 `GetShopCollection`、`SetShopCollection`。订单与售后查询用 `ListSalesOrders`、`GetSalesOrder`、`ListAfterSales`、`GetSalesAfterSale`。订阅客服试算和代录用 `PreviewSalesSubscriptionRefund`、`RecordSubscriptionRefund`，复核与特批分别用 `ReviewSubscriptionRefund`、`ApproveSubscriptionException` |
| 交易财务 `trade-finance` | 收退款查询用 `ListTradePayments`、`ListTradeRefunds`，退款审核用 `ReviewTradeRefund`。商户另付按原绑定期查看，独立授予 `ListExternalPayoutReviews`、`GetExternalPayoutDetail` 和 `PreviewPayoutEvidence`。上传及登记另授 `PreparePayoutEvidence`、`SubmitPayoutEvidence`，独立复核授 `ReviewPayoutEvidence`。渠道账单另核原商户权限。授予 `billRead` 后可按需分配 `ListChannelBills` 和 `GetChannelBill`，导入另授 `billImport` 和 `PrepareChannelBillUpload`、`PrecheckChannelBill`、`ConfirmChannelBill`。财务中心查看、导出单独赋予 `financeRead`、`financeExport`。账单差异用 `ListTradeDifferences`、`ReviewTradeDifference`。退款店主的查看和指定按原销售方绑定期另授 `GetShopRefundOwner`、`SetShopRefundOwner`。独立复核账号须与经办、复核、特批账号分离，店主例外仍须指定、业务证据及额度校验 |

IAM 授予菜单与操作后，还需按[商品目录](../../../../backend/shared/catalog/README.md)逐店授权销方绑定（`sellerBinding`）、启停（`catalog`）、选品（`selection`）、价格（`price`）、上架（`listing`）、陈列（`display`）、网点关联（`location`）、普通销售（`trade`）、收款绑定（`collection`）、业务复核（`review`）及本店财务动作。换绑前的旧单按[原绑定期](../../../../backend/shared/catalog/README.md#换绑后的原单权限)另授。交易和支付分别通过内网 mTLS 调用目录的 `ListTradeShopGrants` 和 `CheckShopFinance`，两者都不分配给员工。商户总账由「收款管理」按商户与员工独立授权。

平台运维配置直联商户和卖方白名单，签约商户由平台员工核准。经营员工在「销售订单」按微信和支付宝分别绑定并启用商户。每店每种方式最多启用一个，租户员工无需录入支付密钥。

服务概览的四个操作共用 `base-subscription-overview-read`。[独立员工站](../../web/README.md#独立员工站)只开放本单位期限和资源包，统一站还提供订阅列表和详情。若员工只需查看资源包，可在服务概览下另建只绑定 `ListResourcePacks` 的读取策略，保留原分组和其他员工的授权。

## 增量开通与核验

1. 在平台站点用获授权的管理员操作普通租户 IAM，以下路径均相对 `/api/base/iam/manage/`。先按 `name` 调 `POST policies/query` 和 `POST operation/query`。同名对象要核对归属、层级、路径、开关与已有绑定，冲突时停止。不要用局部清单调用 `rbac/sync`，[全量同步](../../../../backend/base/iam/internal/biz/rbac_sync.go)会删除来源未包含的操作、策略及关联。
2. 缺失的菜单和操作策略用 `POST policies/add` 逐级创建。`parentID` 用查询返回的实际 ID，菜单挂在示例指定应用下，操作策略挂在所属菜单下并沿用其服务。按清单填写 `level`、`name`、`title`，需启用的项传 `switch: true`。缺失的 RPC 用 `POST operation/add` 登记，`name` 用完整路径。例如 `/api.shared.trade.SharedTradeManagePlus/ListSalesOrders` 的 `package` 为 `api.shared.trade`，`service` 为 `SharedTradeManagePlus`。
3. 用 `GET policies/operations?value=shared-trade-read-ListSalesOrders` 核对绑定。确认不会扩大已有角色权限后，仅对缺项调用 `POST policies/operations/add`，请求体为 `{"name":"shared-trade-read-ListSalesOrders","operations":["/api.shared.trade.SharedTradeManagePlus/ListSalesOrders"]}`。按同一规则处理其余项。
4. 核对租户已开通的模块，在 IAM 中给相应角色分配菜单和选定操作策略。对照[官方店部署](../../shared/README.md#官方店订阅购买)核对实际店铺授权与[卖方财务权限](../../../../backend/shared/payment/README.md#卖方财务权限)。平台套餐上架由平台 IAM 单独管理，见[平台操作清单](../../../docker/base/platform-menu.yaml)中的 `SetPlanSellable`。
5. 分别用买方、销售和财务员工重新登录，核对 `/api/base/iam/portal/my/menu` 和实际页面，确认能查看获权订单且越权审批被拒。回退时仅撤销本次新增的绑定，保留原授权。
