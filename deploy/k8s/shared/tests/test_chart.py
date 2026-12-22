"""检查 Shared Helm 的服务依赖与员工、成员路由。运行需要 Helm 和 PyYAML。"""
import json
import re
import subprocess
import unittest
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[1]


class SharedChartTest(unittest.TestCase):
    def test_operations_service_addresses(self):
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
                self.assertEqual(services["shared-approval"], "shared-approval.dev-shared.svc.cluster.local:10106")
                self.assertEqual(services["shared-ai"], "shared-ai.dev-shared.svc.cluster.local:10105")


    def test_project_contracts_match_public_listeners_and_iam(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "-f", str(CHART.parent / "examples/project-shared-values.yaml"),
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        settings = yaml.safe_load(docs["ConfigMap", "shared-project-config"]["data"]["config.yaml"])
        self.assertEqual(settings["manageAuth"]["addr"], "base-iam.dev-base.svc.cluster.local:10006")
        self.assertEqual(settings["services"]["shared-member"], "shared-member.dev-shared.svc.cluster.local:10114")
        self.assertEqual(settings["services"]["shared-task"], "shared-task.dev-shared.svc.cluster.local:10107")
        self.assertNotIn("processOwner", settings.get("extra", {}))
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        active = {r["id"]: r["value"] for r in rules if r["enabled"]}
        self.assertEqual(set(active), {"shared-project-manage", "shared-project-portal"})
        root = CHART.parents[2]
        api = root / "backend/api/shared/project/v1"
        for role, host, port in (("manage", "staff", 11115), ("portal", "member", 12115)):
            prefix = f"/api/shared/project/{role}/project/"
            route = active["shared-project-" + role]
            paths = [path for file in api.glob("*service.proto") for path in
                     re.findall(r'post\s*:\s*"([^"]+)"', file.read_text()) if path.startswith(prefix)]
            self.assertTrue(paths)
            self.assertCountEqual(route["uris"], paths)
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            self.assertEqual(route["hosts"], [host + ".dev.example.com"])
            stripped = route["plugins"]["proxy-rewrite"]["headers"]["remove"]
            self.assertEqual("X-Md-Global-Identity" in stripped, role == "manage")
            if role == "portal":
                gateway = (root / "deploy/docker/member-web/nginx.conf.template").read_text()
                pattern = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^" + prefix in line)
                self.assertTrue(all(re.fullmatch(pattern, path) for path in paths))
                for action in ("readTenantSetting", "updateTenantSetting", "listGovernance", "appointReplacement"):
                    self.assertIsNone(re.fullmatch(pattern, prefix + action))
        manage = (api / "plus_service.proto").read_text()
        protected = {rpc for note, rpc in re.findall(r"// (.+)\n\s+rpc (\w+)\(", manage) if "[免权限]" not in note}
        self.assertIn("CreateJointProject", protected)
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        assigned = set(re.findall(r"'/api.shared.project.SharedProjectManagePlus/(\w+)'", policies))
        self.assertSetEqual(assigned, protected | {"ListMyProjects"})

    def test_assessment_restricts_both_gateways_to_public_http(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.assessment.enabled=true,services.assessment.image=shared-assessment:test",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["ConfigMap", "shared-assessment-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["services"]["shared-ai"], "shared-ai.dev-shared.svc.cluster.local:10105")
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertEqual(cfg["extra"]["fieldKeyFile"], "/run/service-secret/fields.json")
        ports = docs["Service", "shared-assessment"]["spec"]["ports"]
        self.assertCountEqual([p["port"] for p in ports], [10209, 11209, 12209])
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        by_id = {rule["id"]: rule for rule in rules}
        api = CHART.parents[2] / "backend/api/shared/assessment/v1"
        paths = {path for src in api.glob("*service.proto") for path in
                 re.findall(r'(?:get|post|put|delete|patch)\s*:\s*"([^"]+)"', src.read_text())}
        for role, port, count in (("manage", 11209, 91), ("portal", 12209, 16)):
            route = by_id["shared-assessment-" + role]["value"]
            prefix = "/api/shared/assessment/" + role + "/"
            expected = {p for p in paths if p.startswith(prefix)} - {prefix + "health"}
            self.assertEqual(len(expected), count)
            self.assertCountEqual(route["uris"], expected)
            self.assertEqual(route["hosts"], [role + ".test"])
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])

    def test_elearning_separates_employee_and_member(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.elearning.enabled=true",
            "--set", "services.elearning.config.extra.ownerService=test-bff",
            "--set", "gateway.managed=false",
        ], text=True)
        docs = {d["metadata"]["name"]: d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["shared-elearning-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["extra"]["ownerService"], "test-bff")
        self.assertEqual(cfg["services"]["base-tenant"], "base-tenant.dev-base.svc.cluster.local:10017")
        service = next(doc for doc in yaml.safe_load_all(rendered) if doc and doc["kind"] == "Service")
        self.assertCountEqual([p["port"] for p in service["spec"]["ports"]], [10206, 11206, 12206])
        self.assertNotIn("base-im", cfg["services"])
        self.assertIn("shared-member", cfg["services"])
        self.assertEqual(cfg["manageAuth"]["type"], "iam")

    def test_studio_separates_employee_and_member(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.studio.enabled=true",
            "--set", "gateway.managed=false",
        ], text=True)
        docs = {d["metadata"]["name"]: d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["shared-studio-config"]["data"]["config.yaml"])
        self.assertNotIn("approvalOwner", cfg.get("extra", {}))
        self.assertIn("shared-approval", cfg["services"])
        self.assertEqual(cfg["services"]["base-tenant"], "base-tenant.dev-base.svc.cluster.local:10017")
        service = next(doc for doc in yaml.safe_load_all(rendered) if doc and doc["kind"] == "Service")
        self.assertCountEqual([p["port"] for p in service["spec"]["ports"]], [10208, 11208, 12208])
        self.assertNotIn("base-im", cfg["services"])
        self.assertIn("shared-member", cfg["services"])
        self.assertEqual(cfg["manageAuth"]["type"], "iam")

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


    def test_facility_employee_listeners(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.facility.enabled=true,redis.address=redis:6379",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        configs = {doc["metadata"]["name"]: doc["data"] for doc in yaml.safe_load_all(rendered)
                   if doc and doc["kind"] == "ConfigMap"}
        config = yaml.safe_load(configs["shared-facility-config"]["config.yaml"])
        self.assertEqual(config["manageAuth"], {"type": "iam", "addr": config["services"]["base-iam"]})
        self.assertNotIn("portalAuth", config)
        self.assertNotIn("httpPortal", config["server"])
        rules = {rule["id"]: rule for rule in json.loads(configs["shared-routes"]["apply.json"])["rules"]}
        route = rules["shared-facility-manage"]["value"]
        self.assertEqual(route["hosts"], ["manage.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 11113)
        self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])
        prefix = "/api/shared/facility/manage/"
        self.assertEqual(len(set(route["uris"])), 43)
        self.assertTrue(all(path.startswith(prefix) for path in route["uris"]))
        self.assertIn(prefix + "pairing/approve", route["uris"])
        self.assertIn(prefix + "device/save", route["uris"])
        self.assertNotIn(prefix + "pairing/begin", route["uris"])
        self.assertNotIn(prefix + "preRegistration/claim", route["uris"])
        self.assertFalse(any(path.startswith(prefix + "terminal/") for path in route["uris"]))
        self.assertFalse(rules["shared-facility-portal"]["enabled"])


    def test_resource_employee_routes(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.resource.enabled=true,redis.address=redis:6379",
            "--set", "services.resource.config.extra.trustedStorageHosts[0]=storage.internal",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        docs = {(doc["kind"], doc["metadata"]["name"]): doc for doc in yaml.safe_load_all(rendered) if doc}
        ports = docs["Service", "shared-resource"]["spec"]["ports"]
        self.assertIn({"name": "manage", "port": 11108, "targetPort": "manage"}, ports)
        config = yaml.safe_load(docs["ConfigMap", "shared-resource-config"]["data"]["config.yaml"])
        self.assertIn("shared-approval", config["services"])
        self.assertEqual(config["extra"]["trustedStorageHosts"], ["storage.internal"])
        self.assertEqual(config["manageAuth"], {"type": "iam", "addr": config["services"]["base-iam"]})
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        by_id = {rule["id"]: rule for rule in rules}
        route = by_id["shared-resource-manage"]["value"]
        self.assertEqual(route["hosts"], ["manage.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 11108)
        self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])
        self.assertFalse(by_id["shared-resource-portal"]["enabled"])
        # 当前员工业务契约的路径须完整保留，健康探针由集群单独处理。
        api = CHART.parents[2] / "backend/api/shared/resource/v1"
        paths = set()
        for source in ("auto_service.proto", "plus_service.proto"):
            paths.update(re.findall(r'(?:get|post|put|delete|patch)\s*:\s*"([^"]+)"', (api / source).read_text()))
        self.assertEqual(set(route["uris"]), paths - {"/api/shared/resource/manage/health"})
