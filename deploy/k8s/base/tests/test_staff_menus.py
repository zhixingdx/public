"""普通租户 IAM 的订阅采购、模型与智能体菜单与员工 Web 使用同一套入口。"""
import re
import shlex
import subprocess
import unittest
from pathlib import Path

import yaml

CHART = Path(__file__).resolve().parents[1]
ROOT = CHART.parents[2]
WEB_MENUS = ROOT / "deploy/docker/tenant-web/menus.sql"
MODEL = ("base-subscription-budgets", "shared-ai-runs", "shared-ai-models", "shared-ai-agents", "project-settings")
PURCHASE = ("personal-catalog", "personal-subscription", "shared-catalog", "shared-catalog-scope", "shared-inventory-items", "shared-inventory", "shared-promotion", "shared-fulfillment", "shared-trade", "trade-finance", "payment-partner")


class StaffMenusTest(unittest.TestCase):
    def test_model_operations_match_public_contract(self):
        docker = ROOT / "deploy/docker"
        rbac = yaml.safe_load((docker / "base/platform-menu.yaml").read_text())["extra"]["syncRBAC"]
        menus = {m["id"]: (m["parent_id"], m["path"]) for m in rbac["policies"]["data"]
                 if m["service"] == "base-model"}
        self.assertEqual(menus, {
            "model-root": ("platform-app", "/model-service"), "model-control": ("model-root", "/models/control"),
            "model-config": ("model-control", "/models"), "model-usage": ("model-control", "/models/usage"),
        })
        api = ROOT / "backend/api/base/model/v1"
        tenant = WEB_MENUS.read_text()
        self.assertNotRegex(tenant, r"/api\.shared\.ai\.SharedAiManage(?:Plus)?/(?:\w*Model\w*|GetTenantSetting|SetTenantSetting|GetUsageSummary)'")
        for listener, file in (("Manage", "plus_service.proto"), ("Portal", "plus_portal_service.proto")):
            prefix = f"/api.base.model.BaseModel{listener}Plus/"
            bound = set(re.findall(r'rpc\s+(\w+)\([^;{}]*\)\s+returns\s+\([^;{}]+\)\s*\{\s*option\s+\(google.api.http\)',
                                   (api / file).read_text()))
            self.assertTrue({"RemoveConnection", "RestoreConnection", "RotateCredential", "TestDeployment"} <= bound)
            if listener == "Manage":
                exposed = [op["name"].removeprefix(prefix) for op in rbac["operations"]["data"]
                           if op["name"].startswith(prefix)]
            else:
                exposed = re.findall(r"\('shared-ai-models', '\w+', '" + re.escape(prefix) + r"(\w+)'", tenant)
                for operation in ("RemoveConnection", "RestoreConnection", "RotateCredential", "TestDeployment"):
                    self.assertIn(f"('shared-ai-models', 'manage', '{prefix}{operation}'", tenant)
            self.assertCountEqual(exposed, bound)


    def test_overview_permissions(self):
        example = yaml.safe_load((CHART / "examples/tenant-console-menus.yaml").read_text())
        rows = example["services"]["iam"]["config"]["extra"]["syncRBAC"]["policies"]["data"]
        overview = next(row for row in rows if row["name"] == "base-subscription-overview")
        self.assertEqual(overview["path"], "/system/subscription/overview")
        self.assertEqual(overview["parent_id"], "app-console")
        sql = WEB_MENUS.read_text()
        for op in ("CurrentTerm", "ListResourcePacks"):
            self.assertIn(f"('base-subscription-overview', 'read', '/api.base.subscription.BaseSubscriptionPortalPlus/{op}'", sql)

    def test_credit_budgets_are_separate_from_balance(self):
        actions = re.findall(
            r"\('([^']+)', '([^']*)', '/api\.base\.subscription\.BaseSubscriptionPortalPlus/(ListBudgets|SetBudget)'",
            WEB_MENUS.read_text())
        self.assertCountEqual(actions, [
            ("base-subscription-budgets", "read", "ListBudgets"),
            ("base-subscription-budgets", "write", "SetBudget"),
        ])

    def test_ai_diagnostics_are_independent_of_personal_access(self):
        sql = WEB_MENUS.read_text()
        self.assertNotIn('/api.shared.ai.SharedAiManagePlus/GetMyRun', sql)
        self.assertIn("'shared-ai-runs'", next(line for line in sql.splitlines() if 'policy VARCHAR' in line))
        grants = re.findall(r"\('([^']+)', '([^']*)', '/api.shared.ai.SharedAiManagePlus/(ListRuns|GetRun|ListSteps|GetEvidence)'", sql)
        self.assertCountEqual(grants, [('shared-ai-runs', 'read', method)
                                       for method in ('ListRuns', 'GetRun', 'ListSteps', 'GetEvidence')])

    def test_trials_have_separate_permissions(self):
        sql = WEB_MENUS.read_text()
        expected = {
            "PrepareTrial": "read", "StartTrial": "write", "GetTrial": "read", "CancelRun": "write",
            "PrepareKnowledgeTrial": "read", "StartKnowledgeTrial": "write", "GetKnowledgeTrial": "read",
            "PrepareGroundedTrial": "read", "StartGroundedTrial": "write", "GetGroundedTrial": "read",
            "PrepareReadonlyTrial": "read", "StartReadonlyTrial": "write", "GetReadonlyTrial": "read",
            "CompareRuns": "read", "NominateSample": "write", "ApplyCandidate": "write",
        }
        trial_rpcs = "|".join(expected)
        actions = re.findall(
            rf"\('([^']+)', '([^']*)', '/api.shared.ai.SharedAiManagePlus/({trial_rpcs})'", sql)
        self.assertCountEqual(actions, [('shared-ai-runs', level, name) for name, level in expected.items()])
        self.assertIn("'/api.shared.ai.SharedAiManagePlus/DebugAgent'", next(
            line for line in sql.splitlines() if 'policy VARCHAR' in line))

    def test_cart_actions_are_independent_of_purchase_and_catalog_permissions(self):
        sql = WEB_MENUS.read_text()
        actions = re.findall(r"\('([^']+)', '([^']*)', '/api\.shared\.cart\.([^']+)'", sql)
        self.assertCountEqual(actions, [
            ("personal-catalog", "read", "SharedCartManagePlus/GetMyCart"),
            ("personal-catalog", "write", "SharedCartManagePlus/ChangeMyCart"),
        ])
        self.assertIn("'personal-catalog'", next(line for line in sql.splitlines() if 'policy VARCHAR' in line))
        self.assertIn("package='api.shared.cart' AND NOT FIND_IN_SET('shared-cart',@services)", sql)

    def test_promotion_actions_are_scoped_per_staff_operation(self):
        sql = WEB_MENUS.read_text()
        actions = re.findall(r"\('([^']+)', '([^']*)', '/api\.shared\.promotion\.([^']+)'", sql)
        levels = {
            "read": "ListPromotionShops ListPromotionChoices ListCampaigns GetCampaign GetSharedCampaign PreviewCampaign GetCampaignBudget ListCampaignCoupons ListCampaignMovements InspectPromotionHandover",
            "write": "SaveCampaign SaveSharedCampaign PauseCampaign ResumeCampaign",
            "manage": "EnableShopPromotion PublishCampaign EndCampaign AdjustBudget RecoverCoupon PreparePromotionHandover ConfirmPromotionHandover CancelPromotionHandover",
        }
        expected = [("shared-promotion", level, "SharedPromotionManagePlus/" + name)
                    for level, names in levels.items() for name in names.split()]
        self.assertCountEqual(actions, expected)
        self.assertIn("'shared-promotion'", next(line for line in sql.splitlines() if "policy VARCHAR" in line))
        self.assertIn("'shared-promotion', 'app-console', '/admin/promotion'", sql)

    def test_documented_policy_names_match_seed(self):
        readme = (CHART / "examples/README.md").read_text()
        command = shlex.split(readme.split("```sh\n", 1)[1].split("```", 1)[0])
        self.assertEqual(command[:2], ["awk", "-F'"])
        self.assertEqual(command[-1], str(WEB_MENUS.relative_to(ROOT)))
        result = subprocess.run(command, cwd=ROOT, text=True, capture_output=True, check=True)

        # 按 Docker 中的策略生成表达式核对拆分粒度。智能体管理只导出本次新增的业务授权。
        sql = WEB_MENUS.read_text()
        expression = re.search(r"policy VARCHAR\(\d+\) AS .*?menu IN \(([^)]+)\)", sql)[1]
        per_method = set(re.findall(r"'([^']+)'", expression))
        expected = []
        for menu, level, path, title in re.findall(
                r"\('([^']+)', '(read|write|manage|calibrate|storage)', '(/api\.[^']+)', '([^']+)'\)", sql):
            if menu not in (*PURCHASE, *MODEL, "base-subscription-overview", "base-static-usage"):
                continue
            policy = f"{menu}-{level}"
            if menu == "shared-ai-agents":
                if path.rsplit("/", 1)[1] not in ("ListAgentGrants", "UpsertAgentGrant", "DebugAgent"):
                    continue
                self.assertIn(path, next(line for line in sql.splitlines() if "policy VARCHAR" in line))
            if menu in per_method or menu == "shared-ai-agents":
                policy += "-" + path.rsplit("/", 1)[1]
            expected.append(f"{menu}\t{level}\t{policy}\t{path}\t{title}")
        self.assertCountEqual(result.stdout.splitlines(), expected)

    def test_menus_match_web(self):
        example = yaml.safe_load((CHART / "examples/tenant-console-menus.yaml").read_text())
        rbac = example["services"]["iam"]["config"]["extra"]["syncRBAC"]
        self.assertEqual(set(rbac), {"policies"})
        rows = rbac["policies"]["data"]
        menus = {row["name"]: row for row in rows}
        self.assertEqual(len(rows), len(menus))
        sql = WEB_MENUS.read_text()
        for name in (*PURCHASE, *MODEL, "personal-agents"):
            with self.subTest(menu=name):
                pattern = rf"^  \('{name}', '([^']+)', '([^']+)', '(app-[a-z]+)', (?:'([^']+)'|NULL), (\d+), ([01])\)"
                title, service, app, path, sort, enabled = re.search(pattern, sql, re.MULTILINE).groups()
                self.assertEqual(path is None, name in ("shared-catalog-scope", "shared-inventory-items"))
                root = menus[app]["id"]
                self.assertEqual(menus[name], {
                    "name": name, "level": "menu", "service": service, "title": title,
                    "parent_id": root, "root_id": root, **({"path": path} if path else {}), "sort": int(sort),
                    "switch": enabled == "1",
                })


if __name__ == "__main__":
    unittest.main()
