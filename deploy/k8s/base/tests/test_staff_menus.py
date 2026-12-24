"""普通租户 IAM 的订阅采购菜单与员工 Web 使用同一套入口。"""
import re
import shlex
import subprocess
import unittest
from pathlib import Path

import yaml

CHART = Path(__file__).resolve().parents[1]
ROOT = CHART.parents[2]
WEB_MENUS = ROOT / "deploy/docker/tenant-web/menus.sql"
PURCHASE = ("personal-subscription", "shared-catalog", "shared-trade", "trade-finance")


class StaffMenusTest(unittest.TestCase):
    def test_overview_permissions(self):
        example = yaml.safe_load((CHART / "examples/tenant-console-menus.yaml").read_text())
        rows = example["services"]["iam"]["config"]["extra"]["syncRBAC"]["policies"]["data"]
        overview = next(row for row in rows if row["name"] == "base-subscription-overview")
        self.assertEqual(overview["path"], "/system/subscription/overview")
        self.assertEqual(overview["parent_id"], "app-console")
        sql = WEB_MENUS.read_text()
        for op in ("CurrentTerm", "ListResourcePacks"):
            self.assertIn(f"('base-subscription-overview', 'read', '/api.base.subscription.BaseSubscriptionPortalPlus/{op}'", sql)

    def test_documented_policy_names_match_seed(self):
        readme = (CHART / "examples/README.md").read_text()
        command = shlex.split(readme.split("```sh\n", 1)[1].split("```", 1)[0])
        self.assertEqual(command[:2], ["awk", "-F'"])
        self.assertEqual(command[-1], str(WEB_MENUS.relative_to(ROOT)))
        result = subprocess.run(command, cwd=ROOT, text=True, capture_output=True, check=True)

        # Docker 仅为 action_seed.policy 中列出的采购菜单按 RPC 拆分，概览、存储按级别分组。
        sql = WEB_MENUS.read_text()
        expression = re.search(r"policy VARCHAR\(\d+\) AS .*?menu IN \(([^)]+)\)", sql)[1]
        per_method = set(re.findall(r"'([^']+)'", expression))
        expected = []
        for menu, level, path, title in re.findall(
                r"\('([^']+)', '(read|write|manage|calibrate|storage)', '(/api\.[^']+)', '([^']+)'\)", sql):
            if menu not in (*PURCHASE, "base-subscription-overview", "base-static-usage"):
                continue
            policy = f"{menu}-{level}"
            if menu in per_method:
                policy += "-" + path.rsplit("/", 1)[1]
            expected.append(f"{menu}\t{level}\t{policy}\t{path}\t{title}")
        self.assertCountEqual(result.stdout.splitlines(), expected)

    def test_purchase_menus_match_web(self):
        example = yaml.safe_load((CHART / "examples/tenant-console-menus.yaml").read_text())
        rbac = example["services"]["iam"]["config"]["extra"]["syncRBAC"]
        self.assertEqual(set(rbac), {"policies"})
        rows = rbac["policies"]["data"]
        menus = {row["name"]: row for row in rows}
        self.assertEqual(len(rows), len(menus))
        sql = WEB_MENUS.read_text()
        for name in PURCHASE:
            with self.subTest(menu=name):
                pattern = rf"^  \('{name}', '([^']+)', '([^']+)', '(app-[a-z]+)', '([^']+)', (\d+), ([01])\)"
                title, service, app, path, sort, enabled = re.search(pattern, sql, re.MULTILINE).groups()
                root = menus[app]["id"]
                self.assertEqual(menus[name], {
                    "name": name, "level": "menu", "service": service, "title": title,
                    "parent_id": root, "root_id": root, "path": path, "sort": int(sort),
                    "switch": enabled == "1",
                })


if __name__ == "__main__":
    unittest.main()
