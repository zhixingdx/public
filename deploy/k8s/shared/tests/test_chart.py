"""检查 Shared Helm 的服务依赖与员工、成员路由。运行需要 Helm 和 PyYAML。"""
import json
import subprocess
import unittest
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[1]


class SharedChartTest(unittest.TestCase):
    def test_operations_tenant_directory(self):
        for overrides, base in (([], "dev-base"), (["--set", "baseNamespace=directory"], "directory")):
            with self.subTest(base=base):
                rendered = subprocess.check_output([
                    "helm", "template", "shared", str(CHART), "-n", "dev-shared",
                    "--set", "services.operations.enabled=true",
                    "--set", "services.operations.image=shared-operations:test",
                    "--set", "gateway.managed=false", *overrides,
                ], text=True)
                config = next(doc for doc in yaml.safe_load_all(rendered)
                              if doc and doc["metadata"]["name"] == "shared-operations-config")
                services = yaml.safe_load(config["data"]["config.yaml"])["services"]
                self.assertEqual(services.get("base-tenant"), f"base-tenant.{base}.svc.cluster.local:10017")
                self.assertEqual(services["shared-member"], "shared-member.dev-shared.svc.cluster.local:10114")


    def test_content_tenant_routes(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.content.enabled=true",
            "--set", "services.content.image=shared-content:test",
            "--set", "redis.address=redis:6379",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        configs = {doc["metadata"]["name"]: doc["data"] for doc in yaml.safe_load_all(rendered)
                   if doc and doc["kind"] == "ConfigMap"}
        config = yaml.safe_load(configs["shared-content-config"]["config.yaml"])
        self.assertEqual(config["manageAuth"], {"type": "iam", "addr": config["services"]["base-iam"]})
        self.assertNotIn("portalAuth", config)
        rules = {rule["id"]: rule for rule in json.loads(configs["shared-routes"]["apply.json"])["rules"]}
        for role, port in (("manage", 11102), ("portal", 12102)):
            with self.subTest(role=role):
                rule = rules["shared-content-" + role]
                self.assertTrue(rule["enabled"])
                self.assertEqual(rule["parameters"]["port"], port)
                self.assertEqual(rule["parameters"]["hosts"], [role + ".test"])
                self.assertEqual(rule["parameters"]["uri"], "/api/shared/content/" + role + "/*")
                self.assertNotIn("regex_uri", rule["value"]["plugins"]["proxy-rewrite"])
