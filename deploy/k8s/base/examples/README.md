# 员工订阅采购、店铺收款和存储菜单权限

[普通租户 IAM 示例](tenant-console-menus.yaml)只定义菜单。首次安装且操作表和策略表都为空时，在 [Base 安装命令](../README.md#安装和升级)的环境 values 后追加 `-f deploy/k8s/base/examples/tenant-console-menus.yaml`。Helm 对列表整体替换，已有 `syncRBAC.policies.data` 时先合并要保留的菜单。示例不创建员工、角色或授权。已有 IAM 直接按下文增补。

## 列出员工操作

在仓库根目录执行以下命令，从 [Web 菜单与操作清单](../../../docker/tenant-web/menus.sql) 输出菜单、级别、策略名、完整 RPC 和操作标题。同名策略下的操作会一起授权，分配前核对整个策略。

```sh
awk -F"'" '
  $2 ~ /^(base-static-usage|base-subscription-overview|base-subscription-budgets|shared-ai-models|shared-ai-agents|shared-ai-runs|base-eval|base-eval-review|shared-ai-eval|project-settings|personal-catalog|personal-subscription|shared-catalog|shared-catalog-scope|shared-inventory-items|shared-inventory|shared-promotion|shared-fulfillment|shared-trade|trade-finance|payment-partner)$/ &&
  $4 ~ /^(read|write|manage|calibrate|storage)$/ && $6 ~ /^\/api\./ {
    split($6, rpc, "/")
    policy = $2 "-" $4
    if ($2 == "shared-ai-agents" && rpc[3] !~ /^(ListAgentGrants|UpsertAgentGrant|DebugAgent|QueryAgentBindings|AgentBindingHistory|AgentBindingAssets|PreviewAgentBinding|SaveAgentBindingDraft|PublishAgentBinding|ManageAgentBinding|SetAgentBusinessEligibility)$/) next
    if ($2 !~ /^(base-subscription-overview|base-static-usage|shared-catalog-scope|shared-inventory-items)$/) policy = policy "-" rpc[3]
    print $2 "\t" $4 "\t" policy "\t" $6 "\t" $8
  }
' deploy/docker/tenant-web/menus.sql
```

| 员工入口 | 按岗位选择 |
| --- | --- |
| 选购商品 `personal-catalog` | 在 `/workspace/catalog` 浏览需授予 `ListAccessibleListings`、`DetailAccessibleListing`。部署购物车后，按需单独授予 `personal-catalog-read-GetMyCart` 和 `personal-catalog-write-ChangeMyCart`。已有目录、采购、订阅策略不会自动授予这两个操作。员工只能查看和修改本人的本店购物车。 |
| 存储服务 `base-static-usage` | `read` 查看用量与规则，`write` 修改限额、签发素材和转存，`calibrate` 手动核对，`storage` 单独授予配置自有桶的管理员。同一级别的操作一起授权。 |
| AI 点数预算 `base-subscription-budgets` | `ListBudgets` 仅查看本单位规则，能调整限额的员工另授 `SetBudget`。与模型配置、账务和服务概览分开授权。 |
| 服务概览 `base-subscription-overview` | 已登录员工可通过 [`CurrentTerm`](../../../../backend/base/subscription/README.md) 读取本单位期限，免操作权限校验。查看资源包另需 `ListResourcePacks`。 |
| 订阅采购 `personal-subscription` | 买方选购、报价、下单、付款及售后按操作分配。续期复用采购流程。 |
| 模型管理 `shared-ai-models` | 读取余额需 `MyCreditBalance`，翻译测试单独授予 `TranslateText`。按职责授予模型配置、凭据轮换、归档、恢复、发布、试用或平台资源消费明细。 |
| 智能体管理 `shared-ai-agents` | 查询和维护业务授权分别为 `ListAgentGrants`、`UpsertAgentGrant`。隔离试验要求单独授予 `shared-ai-agents-manage-DebugAgent`。业务绑定的查询、历史、候选、预检、存稿、发布、启停和单版资格均按方法分别授权。 |
| 项目管理 `project-settings` | 使用 `ListAssistantBindings` 查询本单位当前操作的候选绑定和可固定的发布版，另授 `ReadTenantSetting` 读取设置、`UpdateTenantSetting` 修改配置。个人办理仍按当前项目资格核验。 |
| 我的评阅 `base-eval-review` | 需同时部署 `base-eval` 和 `shared-ai`。独立评阅员工仅获 `ClaimReview`、`OpenReviewMaterial`、`SubmitReview`、`WithdrawReview` 和 `DecideReview`，并登记到单位及渠道的评阅名单。不可兼授实验、标注、调试、报告和审计读取权限。 |
| 评测资产 `base-eval` | 单独授权 `ListAssets`、`GetAsset`、`ListSamples` 查询与 `SaveDraft`、`WriteSample` 编写。发布、激活、启用、停用与查阅标注分别为 `PublishAsset`、`ActivateAsset`、`EnableAsset`、`DisableAsset`、`ReadExpectation`。查看本人报告另授 `ReadReport`。组织证明需独立授权 `GetAttestation`、`NominateAttestation`、`RevokeAttestation`。消费单位只核验指定证明。 |
| 评测实验 `shared-ai-eval` | 需同时部署 `base-eval` 与 `shared-ai`。授权 `ListPublished` 选版，`PrepareEvalBatch` 和 `DetailAgent` 预览。后者单列为 `shared-ai-eval-read-DetailAgent`，只绑定 `/api.shared.ai.SharedAiManage/DetailAgent`，不必授予智能体管理整组读取权限。允许执行时另授 `StartEvalBatch`、`GetEvalBatch`、`StopEvalBatch`。读取本人报告需 `ReadReport`。单独执行无需资产维护或读标注权。另按[评测授权](../../../../backend/shared/ai/docs/evaluation.md)配置目标、合成语料与费用上限。 |
| 运行诊断 `shared-ai-runs` | 分别授予 `ListRuns`、`GetRun`、`ListSteps`、`GetEvidence`。菜单与智能体维护权独立。员工只能查当前单位治理范围内的摘要，证据每次读取均需来源授权。 |
| 仅检索 `shared-ai-runs` | 独立分配 `PrepareKnowledgeTrial`、`StartKnowledgeTrial`、`GetKnowledgeTrial`。另需 `DebugAgent`，预览和查看报告需要 `DetailAgent`，取消需要 `CancelRun`。按[有限员工批次](../../../../backend/shared/ai/docs/knowledge-trials.md)和知识侧登记共同放行。 |
| 真实智能体 `shared-ai-runs` | 独立授予 `PrepareAgentTrial`、`StartAgentTrial`、`GetAgentTrial`。预览和启动还需 `DebugAgent`、`DetailAgent`。真实智能体实验另需 `shared-ai-eval` 对应操作，普通检索和送模授权不覆盖真实智能体。见[调试与评测](../../../../docs/ai-agent-debug-evaluation.md)。 |
| 检索后生成 `shared-ai-runs` | 单独授予 `PrepareGroundedTrial`、`StartGroundedTrial`、`GetGroundedTrial`。预览和启动需 `DebugAgent` 与 `DetailAgent`。仅对照本人已核准的资料。操作权限不等于允许外发，另见[送模授权](../../../../docs/ai-knowledge-generation.md)。 |
| 仅真实模型 `shared-ai-runs` | 仅为选定单位和员工单独授予预览 `PrepareReadonlyTrial`、真实调用 `StartReadonlyTrial` 和查单 `GetReadonlyTrial`。沿用 `DebugAgent` 和 `CancelRun`，菜单、调试、模拟和查询权均不包含真实调用。启动时另校验当前白名单、获准部署及预算。 |
| 隔离试验 `shared-ai-runs` | 准备、查询、比较分别授予 `PrepareTrial`、`GetTrial`、`CompareRuns`。开始、取消、提名、写回分别授予 `StartTrial`、`CancelRun`、`NominateSample`、`ApplyCandidate`。所有动作同时要求 `DebugAgent`。启动试验需同时授予准备和查询权限，取消、比较、提名、写回均需查询权限。从原运行分叉另需 `GetRun`、`ListSteps`，复用资料须获 `GetEvidence` 并按来源复核。指定智能体另需 `DetailAgent`，写回还需 `EditAgentDraft` 且受试版本未变。只改草稿，不自动发布。 |
| 智能体广场 `personal-agents` | 个人菜单按员工会话与上架可见范围访问。`GetMyRun` 按已登录本人和来源可见性校验，免单独机构动作。成员另用成员站 Portal。 |
| 商品目录 `shared-catalog` | 官方店套餐草稿需 `ListShopSubscriptionPlans`、`SaveSubscriptionDraft`。门店整款选版依次使用 `ListSelectableProductVersions`、`PreviewShopProductChange`、`ApplyShopProductChange`。复售另授 `ResumeShopProduct`。上传按对应草稿权限核验。主体核准、销方绑定、发布、定价和上下架分别按职责授予。店铺授权管理员另需 `ListShopGrants`、`SetShopGrant` |
| 履约工单 `shared-fulfillment` | 查询按方法授予 `ListWorkShops`、`ListWorkOrders`、`GetWorkOrder`，还需店铺 `fulfillRead`。开工另授 `StartWork` 与 `serviceStart`，交付或更正另授 `SubmitProof` 与 `serviceSubmit`。按原销方绑定期核权，人工服务须授整店。 |
| 库存品查询 `shared-inventory-items` | 无页面。`shared-inventory-items-read` 仅授 `ListStockItems`，可用于目录挑选实物对应的品号，不开放库点和数量信息。 |
| 库存管理 `shared-inventory` | 登记或启停库存品用 `SaveStockItem`。按 `ListSupplyOptions` 选择店铺网点后开仓，另授 `CreateStockLocation`。`ListGrantLocations`、`ListStockGrants` 和 `SaveStockGrant` 独立管理库点授权。查询本人库点、配置、查供货关系与配置供货分别授 `ListStockLocations`、`SaveStockLocation`、`ListSupplyBindings`、`SaveSupplyBinding`，还须满足库点与目录授权。 |
| 库存数量账 `shared-inventory` | `ListStockLocations` 与库点查看权提供选库入口。分开授予 `ListBalances`、`ListReceipts`、`ListReceiptInspections`、`ListMovements` 和 `CheckStockDay`。查原件另授 `PreviewStockEvidence`。收货授 `PrepareStockEvidence`、`ReceiveStock` 与库点 `receive`，选品还需品号查询。质检或退供授 `PrepareStockEvidence`、`InspectReceipt` 和库点 `inspect`。安全库存授 `PreviewSafetyStock`、`SetSafetyStock` 和库点 `configure`。 |
| 退回验收 `shared-inventory` | `ListStockLocations` 与库点 `read` 提供入口。分别授予 `ListReturns` 和 `GetReturn` 查询退回及明细。登记验收须有库点 `inspect`、`PrepareStockEvidence` 和 `InspectReturn`。查看验收原件另授 `PreviewStockEvidence`。普通到货质检与销售退回验收分开授权。 |
| 盘点和报损 `shared-inventory` | `ListStockLocations`、`ListBalances` 与库点 `read` 提供库存余额入口。提交凭证需 `PrepareStockEvidence`。盘点另授 `count` 和 `SubmitCount`，报损另授 `damage` 和 `ReportDamage`。查看在途承诺需 `ListReservations`。 |
| 差异复核与导出 `shared-inventory` | 分开授予 `ListAdjustments` 和 `GetAdjustment`。独立复核另授库点 `review` 与 `ReviewAdjustment`，导出另授库点 `export` 与 `ExportAdjustments`。查看原件另授 `PreviewStockEvidence`。 |
| 单人调账 `shared-inventory` | 规则按库点和库存品设置。库点 `configure` 之外，查看授 `GetAdjustmentPolicy`，配置另授 `SetAdjustmentPolicy`。 |
| 店铺可售量 `shared-inventory` | `GetShopAvailability` 与目录 `stockRead` 允许店员按获权店点查本次可购上限，无需仓管授权。 |
| 本人店铺和原单范围 `shared-catalog-scope` | 无页面。办理销售、复核、收款配置或店铺财务时，须给租户和对应员工角色授予 `shared-catalog-scope-read`，仅含 `ListMyShopScopes`。无需开通商品目录管理页面。商户总账另行授权 |
| 收款管理 `payment-partner` | 查看商户与进度用 `ListMyPartners`。微信进件另授 `RefreshPartnerApplication`、`UploadPartnerImage`、`SubmitPartnerApplication`。支付宝授权另授 `StartAlipayAuthorization`、`RefreshAlipayAuthorization`。申请解约用 `RequestPartnerExit`。查看和调整商户单人退款限额分别授予 `GetRefundLimit`、`SetRefundLimit`。商户总账授权管理员另需 `GetMerchantGrant`、`SetMerchantGrant` |
| 单位采购 `personal-purchases` | `GetDeliveryBatches`、`AcceptServiceBatch`、`DecideExtension` 分别授权续查交付批次、整批查收和延期决定。在「我的订单」查看本人下单不含这些单位动作。 |
| 人工服务 `shared-trade` | `SetServicePolicy` 配置本店接单和服务期限。按原销方范围授予 `AcceptOrder`、`RejectOrder`、`ProposeExtension`、`GetSalesBatches` 办理接单、拒单、延期申请及交付批次查询。开工和举证只在「履约工单」办理。 |
| 销售订单 `shared-trade` | 启停交易用 `GetShopGate`、`SetShopGate`。换销方前核清用 `CheckShopDrain`。申请授权用 `SubmitMerchantUse`，按支付方式查看与绑定店铺商户用 `GetShopCollection`、`SetShopCollection`。订单与售后查询用 `ListSalesOrders`、`GetSalesOrder`、`ListAfterSales`、`GetSalesAfterSale`。订阅客服试算和代录用 `PreviewSalesSubscriptionRefund`、`RecordSubscriptionRefund`，复核与特批分别用 `ReviewSubscriptionRefund`、`ApproveSubscriptionException` |
| 交易财务 `trade-finance` | 交易管理端按原经营期办理。支付员工端另授 `ConfirmShopFinance` 和 `GetShopFinanceConfirmation` 核实单次本人操作。收退款查询用 `ListTradePayments`、`ListTradeRefunds`，退款审核用 `ReviewTradeRefund`。商户另付按原绑定期查看，独立授予 `ListExternalPayoutReviews`、`GetExternalPayoutDetail` 和 `PreviewPayoutEvidence`。上传及登记另授 `PreparePayoutEvidence`、`SubmitPayoutEvidence`，独立复核授 `ReviewPayoutEvidence`。渠道账单另核原商户权限。授予 `billRead` 后可按需分配 `ListChannelBills` 和 `GetChannelBill`，导入另授 `billImport` 和 `PrepareChannelBillUpload`、`PrecheckChannelBill`、`ConfirmChannelBill`。财务中心查看、导出单独赋予 `financeRead`、`financeExport`。账单差异用 `ListTradeDifferences`、`ReviewTradeDifference`。退款店主的查看和指定按原销售方绑定期另授 `GetShopRefundOwner`、`SetShopRefundOwner`。独立复核账号须与经办、复核、特批账号分离，店主例外仍须指定、业务证据及额度校验 |

IAM 授予菜单与操作后，还需按[商品目录](../../../../backend/shared/catalog/README.md)逐店授权销方绑定（`sellerBinding`）、启停（`catalog`）、选品（`selection`）、价格（`price`）、上架（`listing`）、陈列（`display`）、网点关联（`location`）、普通销售（`trade`）、收款绑定（`collection`）、业务复核（`review`）及本店财务动作。换绑前的旧单按[原绑定期](../../../../backend/shared/catalog/README.md#换绑后的原单权限)另授。交易通过内网 mTLS 调用目录的 `ListTradeShopGrants` 和 `CheckShopFinance`，两者都不分配给员工。商户总账由「收款管理」按商户与员工独立授权。

平台运维配置直联商户和卖方白名单，签约商户由平台员工核准。经营员工在「销售订单」按微信和支付宝分别绑定并启用商户。每店每种方式最多启用一个，租户员工无需录入支付密钥。

服务概览的四个操作共用 `base-subscription-overview-read`。[独立员工站](../../web/README.md#独立员工站)开放本单位期限、资源包、点数余额与预算，统一站还提供订阅列表和详情。若员工只需查看资源包，可在服务概览下另建只绑定 `ListResourcePacks` 的读取策略，保留原分组和其他员工的授权。

## 增量开通与核验

1. 在平台站点用获授权的管理员操作普通租户 IAM，以下路径均相对 `/api/base/iam/manage/`。先按 `name` 调 `POST policies/query` 和 `POST operation/query`。同名对象要核对归属、层级、路径、开关与已有绑定，冲突时停止。不要用局部清单调用 `rbac/sync`，[全量同步](../../../../backend/base/iam/internal/biz/rbac_sync.go)会删除来源未包含的操作、策略及关联。
2. 缺失的菜单和操作策略用 `POST policies/add` 逐级创建。`parentID` 用查询返回的实际 ID，菜单挂在示例指定应用下，操作策略挂在所属菜单下并沿用其服务。按清单填写 `level`、`name`、`title`，需启用的项传 `switch: true`。缺失的 RPC 用 `POST operation/add` 登记，`name` 用完整路径。例如 `/api.shared.trade.SharedTradeManagePlus/ListSalesOrders` 的 `package` 为 `api.shared.trade`，`service` 为 `SharedTradeManagePlus`。
3. 用 `GET policies/operations?value=shared-trade-read-ListSalesOrders` 核对绑定。确认不会扩大已有角色权限后，仅对缺项调用 `POST policies/operations/add`，请求体为 `{"name":"shared-trade-read-ListSalesOrders","operations":["/api.shared.trade.SharedTradeManagePlus/ListSalesOrders"]}`。按同一规则处理其余项。
4. 核对租户已开通的模块，在 IAM 中给相应角色分配菜单和选定操作策略。对照[官方店部署](../../shared/README.md#官方店订阅购买)核对实际店铺授权与[卖方财务权限](../../../../backend/base/payment/README.md#卖方财务权限)。平台套餐上架由平台 IAM 单独管理，见[平台操作清单](../../../docker/base/platform-menu.yaml)中的 `SetPlanSellable`。
5. 分别用买方、销售和财务员工重新登录，核对 `/api/base/iam/portal/my/menu` 和实际页面，确认能查看获权订单且越权审批被拒。回退时仅撤销本次新增的绑定，保留原授权。
