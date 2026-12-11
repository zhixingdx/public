"""检查 Shared Helm 渲染给运营服务的依赖地址。运行需要 Helm 和 PyYAML。"""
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
