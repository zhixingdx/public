"""检查基础服务目录、依赖图和每个环境的路由归属。运行需要 Helm 和 PyYAML。"""
import json
import subprocess
import unittest
from graphlib import TopologicalSorter
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[1]
ROOT = CHART.parents[2]
CATALOG = yaml.safe_load((CHART / "catalog.yaml").read_text())


def render(namespace, values):
    return subprocess.run(
        ["helm", "template", "base", str(CHART), "-n", namespace, "-f", "-"],
        input=json.dumps(values), text=True, capture_output=True,
    )


class BaseChartTest(unittest.TestCase):
    def test_graph_and_routes(self):
        names = {path.parents[1].name for path in (ROOT / "backend/base").glob("*/configs/config.yaml")}
        self.assertEqual(names, set(CATALOG) - {"platform-iam"})
        graph = TopologicalSorter({k: v["requires"] for k, v in CATALOG.items()})
        self.assertEqual(set(graph.static_order()), set(CATALOG))
        for namespace in ("dev-base", "test-base", "poc-base"):
            with self.subTest(namespace=namespace):
                values = {
                    "services": {name: {"enabled": True} for name in names},
                    "platformIAM": {"enabled": True},
                    "shared": {
                        "mysql": "mysql:3306", "redis": "redis:6379", "auditProject": namespace,
                        "objectStore": {"endpoint": "https://s3.example.invalid", "region": "test", "bucket": namespace},
                    },
                    "gateway": {"manageHosts": [namespace + ".example.invalid"]},
                }
                result = render(namespace, values)
                self.assertEqual(result.returncode, 0, result.stderr)
                docs = [o for o in yaml.safe_load_all(result.stdout) if o]
                services = {o["metadata"]["name"]: o["spec"]["ports"] for o in docs if o["kind"] == "Service"}
                deployments = [o for o in docs if o["kind"] == "Deployment"]
                self.assertEqual(len(deployments), len(CATALOG))
                for deploy in deployments:
                    name = deploy["metadata"]["name"]
                    key = "platform-iam" if name == "platform-base-iam" else name[5:]
                    pod = deploy["spec"]["template"]["spec"]
                    endpoints = pod["initContainers"][0]["args"][2:]
                    for dep in CATALOG[key]["requires"]:
                        target = "platform-base-iam" if dep == "platform-iam" else "base-" + dep
                        self.assertIn(f"{target}:{CATALOG[dep]['ports']['grpc']}", endpoints)
                cfg = yaml.safe_load(next(o["data"]["config.yaml"] for o in docs if o["metadata"]["name"] == "base-user-config"))
                self.assertEqual(cfg["data"]["redis"]["db"], {"dev-base": 0, "test-base": 5, "poc-base": 10}[namespace])
                self.assertEqual(cfg["data"]["cache"]["prefix"], namespace + ":base-user:")
                rules = next(o["data"] for o in docs if o["metadata"]["name"] == "base-routes")
                active = [r for r in json.loads(rules["apply.json"])["rules"] if r["enabled"]]
                self.assertEqual({r["id"] for r in active}, {
                    f"base-{name}-manage" for name in names if "manage" in CATALOG[name]["ports"]
                })
                for rule in active:
                    params = rule["parameters"]
                    self.assertIn(params["port"], [p["port"] for p in services[params["service"]] if p["name"] == "manage"])
                    self.assertEqual(params["hosts"], values["gateway"]["manageHosts"])
                self.assertTrue(all(not r["enabled"] for r in json.loads(rules["remove.json"])["rules"]))

    def test_missing_dependency_is_named(self):
        result = render("dev-base", {"services": {"rag": {"enabled": True}}})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("shared.services.base-audit", result.stderr)

    def test_iam_roles(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        external = "platform-iam.identity.svc:10006"
        for local_platform in (True, False):
            with self.subTest(local_platform=local_platform):
                values["platformIAM"]["enabled"] = local_platform
                if not local_platform:
                    values["shared"]["services"] = {"platform-base-iam": external}
                result = render("dev-base", values)
                self.assertEqual(result.returncode, 0, result.stderr)
                configs = {doc["metadata"]["name"]: yaml.safe_load(doc["data"]["config.yaml"])
                           for doc in yaml.safe_load_all(result.stdout)
                           if doc and doc["kind"] == "ConfigMap" and "config.yaml" in doc["data"]}
                tenant = configs["base-iam-config"]
                self.assertEqual(tenant.get("manageAuth"), {
                    "type": "iam", "addr": "platform-base-iam:10006" if local_platform else external,
                    "tenantID": "1000",
                })
                self.assertFalse(tenant["extra"].get("disable_join_openings", False))
                if local_platform:
                    platform = configs["platform-base-iam-config"]
                    self.assertIs(platform["extra"].get("disable_join_openings"), True)
                    self.assertNotIn("manageAuth", platform)

    def test_disabled_iam_route_releases_host(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["gateway"]["platformManageHosts"] = values["gateway"]["manageHosts"]
        self.assertIn("需要不同域名", render("dev-base", values).stderr)
        values["platformIAM"]["routes"] = {"manage": False}
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        rules = next(doc["data"]["apply.json"] for doc in yaml.safe_load_all(result.stdout)
                     if doc and doc["metadata"]["name"] == "base-routes")
        active = {rule["id"]: rule["enabled"] for rule in json.loads(rules)["rules"]}
        self.assertTrue(active["base-iam-manage"])
        self.assertFalse(active["platform-base-iam-manage"])


if __name__ == "__main__":
    unittest.main()
