-- 独立 App 菜单及其操作。只登记策略，不授予任何单位、角色或员工。
CREATE TEMPORARY TABLE mobile_menu (
  name VARCHAR(64) PRIMARY KEY, title VARCHAR(64), service VARCHAR(64),
  path VARCHAR(128) UNIQUE, sort INT, enabled BOOLEAN
) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin;
INSERT INTO mobile_menu VALUES
  ('mobile-audit', '审计记录', 'base-audit', '/audit', 10, 1),
  ('mobile-regions', '地区目录', 'base-dataset', '/regions', 20, 1),
  ('mobile-directory', '员工通讯录', 'base-iam', '/directory', 30, 1),
  ('mobile-im', '即时通信用户', 'base-im', '/im', 40, 1),
  ('mobile-notifications', '短信记录', 'base-notify', '/notifications', 50, 1),
  ('mobile-ontology', '本体目录', 'base-ontology', '/ontology', 60, 1),
  ('mobile-knowledge', '知识库', 'base-knowledge', '/knowledge', 70, 1),
  ('mobile-statistics', '统计查询', 'base-stat', '/statistics', 80, 0),
  ('mobile-storage', '存储用量', 'base-static', '/storage', 90, 1),
  ('mobile-subscription', '服务概览', 'base-subscription', '/subscription', 100, 1),
  ('mobile-organization', '单位信息', 'base-tenant', '/organization', 110, 1),
  ('mobile-mini-programs', '微信小程序', 'base-wechat', '/mini-programs', 120, 1),
  ('mobile-agents', '智能体广场', 'shared-ai', '/agents', 130, 1),
  ('mobile-approvals', '审批中心', 'shared-approval', '/approvals', 140, 1),
  ('mobile-calendars', '我的日历', 'shared-calendar', '/calendars', 150, 1),
  ('mobile-comments', '评论主题', 'shared-comment', '/comments', 160, 0),
  ('mobile-articles', '文章管理', 'shared-content', '/articles', 170, 1),
  ('mobile-buildings', '建筑与场地', 'shared-facility', '/buildings', 180, 1),
  ('mobile-applications', '应用目录', 'shared-frontend', '/applications', 190, 1),
  ('mobile-activities', '活动管理', 'shared-operations', '/activities', 200, 1),
  ('mobile-orders', '我的订单', 'shared-payment', '/orders', 210, 1),
  ('mobile-resources', '组织资料', 'shared-resource', '/resources', 220, 1),
  ('mobile-tasks', '我的任务', 'shared-task', '/tasks', 230, 1);

CREATE TEMPORARY TABLE mobile_action (
  menu VARCHAR(64), level VARCHAR(16), name VARCHAR(160) PRIMARY KEY, title VARCHAR(128),
  policy VARCHAR(96) AS (CONCAT_WS('-',menu,level,IF(menu='mobile-approvals',SUBSTRING_INDEX(name,'/',-1),NULL))),
  service VARCHAR(64) AS (SUBSTRING_INDEX(SUBSTRING_INDEX(name,'/',2),'.',-1)),
  package VARCHAR(64) AS (SUBSTRING_INDEX(SUBSTRING(name,2),'.',3))
) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin;
INSERT INTO mobile_action (menu,level,name,title) VALUES
  ('mobile-audit', 'read', '/api.base.audit.BaseAuditPortalPlus/QueryRecords', '查看审计记录'),
  ('mobile-regions', 'read', '/api.base.dataset.BaseDatasetPortalPlus/ListRegionChildren', '查看地区目录'),
  ('mobile-directory', 'read', '/api.base.iam.BaseIamPortalPlus/QueryAccessibleStaffs', '查看员工通讯录'),
  ('mobile-im', 'read', '/api.base.im.BaseImPortal/MultiIMUser', '查看即时通信用户'),
  ('mobile-notifications', 'read', '/api.base.notify.BaseNotifyPortal/ListSmsRecord', '查看短信记录'),
  ('mobile-ontology', 'read', '/api.base.ontology.BaseOntologyPortalPlus/ListAgentScopes', '查看本体目录'),
  ('mobile-knowledge', 'read', '/api.base.knowledge.BaseKnowledgePortalPlus/ListAccessibleLibraries', '查看知识库'),
  ('mobile-knowledge', 'read', '/api.base.knowledge.BaseKnowledgePortalPlus/Search', '检索知识库资料'),
  ('mobile-knowledge', 'read', '/api.base.knowledge.BaseKnowledgePortalPlus/GetOutline', '浏览资料目录'),
  ('mobile-knowledge', 'read', '/api.base.knowledge.BaseKnowledgePortalPlus/ReadNodes', '点读目录原文'),
  ('mobile-knowledge', 'read', '/api.base.knowledge.BaseKnowledgePortalPlus/ResolveCitation', '查看检索结果出处'),
  ('mobile-statistics', 'read', '/api.base.stat.BaseStatPortalPlus/ExecStatQuery', '查看统计查询'),
  ('mobile-storage', 'read', '/api.base.static.BaseStaticPortalPlus/GetTenantStorageUsage', '查看存储用量'),
  ('mobile-subscription', 'read', '/api.base.subscription.BaseSubscriptionPortalPlus/CurrentTerm', '查看本单位服务期限'),
  ('mobile-subscription', 'read', '/api.base.subscription.BaseSubscriptionPortalPlus/ListResourcePacks', '查看本单位资源包'),
  ('mobile-organization', 'read', '/api.base.tenant.BaseTenantPortalPlus/GetTenantInfo', '查看单位信息'),
  ('mobile-mini-programs', 'read', '/api.base.wechat.BaseWechatPortal/ListMiniprogram', '查看微信小程序'),
  ('mobile-agents', 'read', '/api.shared.ai.SharedAiManagePlus/ListPlazaAgents', '查看智能体广场'),
  ('mobile-approvals', 'read', '/api.shared.approval.SharedApprovalManagePlus/ListMyApprovals', '查看审批中心'),
  ('mobile-approvals', 'read', '/api.shared.approval.SharedApprovalManagePlus/ReadMyApproval', '查阅申请与审批历史'),
  ('mobile-approvals', 'read', '/api.shared.approval.SharedApprovalManagePlus/ListPublishedProcesses', '查询可申请事项'),
  ('mobile-approvals', 'read', '/api.shared.approval.SharedApprovalManagePlus/PreviewAttachment', '预览当前授权附件'),
  ('mobile-approvals', 'write', '/api.shared.approval.SharedApprovalManagePlus/ActOnApproval', '办理本人任务'),
  ('mobile-approvals', 'write', '/api.shared.approval.SharedApprovalManagePlus/SubmitMyApplication', '提交申请'),
  ('mobile-approvals', 'write', '/api.shared.approval.SharedApprovalManagePlus/SaveMyDraft', '保存申请草稿'),
  ('mobile-calendars', 'read', '/api.shared.calendar.SharedCalendarManagePlus/ListMyCalendars', '查看我的日历'),
  ('mobile-articles', 'read', '/api.shared.content.SharedContentManage/ListArticle', '查看文章管理'),
  ('mobile-buildings', 'read', '/api.shared.facility.SharedFacilityManage/ListBuilding', '查看建筑与场地'),
  ('mobile-applications', 'read', '/api.shared.frontend.SharedFrontendManage/ListApp', '查看应用目录'),
  ('mobile-activities', 'read', '/api.shared.operations.SharedOperationsManage/ListActivity', '查看活动管理'),
  ('mobile-orders', 'read', '/api.shared.payment.SharedPaymentPortalPlus/ListMyOrders', '查看我的订单'),
  ('mobile-resources', 'read', '/api.shared.resource.SharedResourceManagePlus/ListLibrary', '查看组织资料'),
  ('mobile-tasks', 'read', '/api.shared.task.SharedTaskManagePlus/ListMyTasks', '查询本人任务'),
  ('mobile-tasks', 'read', '/api.shared.task.SharedTaskManagePlus/CountMyTasks', '统计本人任务'),
  ('mobile-tasks', 'read', '/api.shared.task.SharedTaskManagePlus/ReadMyTask', '读取本人指派详情并标记已读'),
  ('mobile-tasks', 'write', '/api.shared.task.SharedTaskManagePlus/CompleteMyTask', '确认本人简单任务'),
  ('mobile-tasks', 'write', '/api.shared.task.SharedTaskManagePlus/StartMyTask', '开始办理本人任务'),
  ('mobile-tasks', 'write', '/api.shared.task.SharedTaskManagePlus/SaveMyDraft', '保存本人表单草稿'),
  ('mobile-tasks', 'write', '/api.shared.task.SharedTaskManagePlus/SubmitMyTask', '正式提交本人表单'),
  ('mobile-tasks', 'write', '/api.shared.task.SharedTaskManagePlus/HideMyTask', '收纳本人已结束任务');

DELETE FROM mobile_menu WHERE NOT FIND_IN_SET(service,@services);
DELETE a FROM mobile_action a LEFT JOIN mobile_menu m ON m.name=a.menu WHERE m.name IS NULL;

START TRANSACTION;
-- IAM 用 app- 加请求标识查找根策略，主键长度只有 15，单独指定短 ID。
INSERT INTO policies (id,name,title,level,service,root_id,parent_id,sort,`switch`,create_time,update_time)
SELECT 'app-ws-mobile','app-workspace-app','移动工作台','app','base-iam','app-ws-mobile','',40,1,NOW(),NOW()
WHERE NOT EXISTS (SELECT 1 FROM policies WHERE name='app-workspace-app');
SET @added = ROW_COUNT();
SET @root = (SELECT id FROM policies WHERE name='app-workspace-app' AND level='app'
  AND root_id=id AND COALESCE(parent_id,'')='' AND service='base-iam');

INSERT INTO policies (id,name,title,level,service,root_id,parent_id,path,sort,`switch`,create_time,update_time)
SELECT CONCAT('mm',LEFT(SHA2(m.name,256),13)),m.name,m.title,'menu',m.service,@root,@root,m.path,m.sort,m.enabled,NOW(),NOW()
FROM mobile_menu m LEFT JOIN policies p ON p.name=m.name WHERE p.id IS NULL AND @root IS NOT NULL;
SET @added = @added + ROW_COUNT();

INSERT INTO policies (id,name,title,level,service,root_id,parent_id,sort,`switch`,create_time,update_time)
SELECT CONCAT('ma',LEFT(SHA2(a.policy,256),13)),a.policy,a.title,a.level,m.service,@root,m.id,10,1,NOW(),NOW()
-- 同一页面的多个本人命令共用读写策略，每个操作仍逐一关联至该策略。
FROM (
  SELECT menu,level,policy,CASE WHEN COUNT(*)=1 THEN MAX(title)
    WHEN menu='mobile-subscription' THEN '查看本单位服务概览'
    WHEN menu='mobile-knowledge' THEN '知识库检索与点读'
    WHEN level='read' THEN '查看我的任务' ELSE '办理我的任务' END AS title
  FROM mobile_action GROUP BY menu,level,policy
) a JOIN policies m ON m.name=a.menu LEFT JOIN policies p ON p.name=a.policy
WHERE p.id IS NULL AND @root IS NOT NULL;
SET @added = @added + ROW_COUNT();

INSERT INTO operations (id,name,title,package,service,create_time,update_time)
SELECT CONCAT('mo',LEFT(SHA2(a.name,256),13)),a.name,a.title,a.package,a.service,NOW(),NOW()
FROM mobile_action a LEFT JOIN operations o ON o.name=a.name WHERE o.id IS NULL;
SET @added = @added + ROW_COUNT();

SET @ready = @root IS NOT NULL AND NOT EXISTS (
  SELECT 1 FROM mobile_menu s LEFT JOIN policies m ON m.name=s.name
  LEFT JOIN policies other ON other.root_id=@root AND other.path=s.path AND other.id<>m.id
  WHERE m.id IS NULL OR m.level<>'menu' OR m.service<>s.service OR NOT(m.root_id <=> @root)
    OR NOT(m.parent_id <=> @root) OR NOT(m.path <=> s.path) OR other.id IS NOT NULL
) AND NOT EXISTS (
  SELECT 1 FROM mobile_action a JOIN policies m ON m.name=a.menu
  LEFT JOIN policies p ON p.name=a.policy LEFT JOIN operations o ON o.name=a.name
  WHERE p.id IS NULL OR p.level<>a.level OR p.service<>m.service OR p.path IS NOT NULL
    OR NOT(p.root_id <=> @root) OR NOT(p.parent_id <=> m.id)
    OR o.id IS NULL OR o.service<>a.service OR o.package<>a.package
);
INSERT INTO casbin_rules (ptype,v0,v1,v2,v3)
SELECT 'p',CONCAT('p:',a.policy),'0',a.name,'_' FROM mobile_action a
WHERE NOT EXISTS (SELECT 1 FROM casbin_rules WHERE ptype='p' AND v0=CONCAT('p:',a.policy) AND v1='0' AND v2=a.name AND v3='_');
SET @added = @added + ROW_COUNT();
SET @finish = IF(@ready,'COMMIT','ROLLBACK');
PREPARE finish_mobile FROM @finish;
EXECUTE finish_mobile;
DEALLOCATE PREPARE finish_mobile;
SELECT IF(@ready,@added,'移动菜单冲突，已回滚');
