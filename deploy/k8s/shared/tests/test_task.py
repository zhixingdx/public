"""核对三服务的发件箱入口、权限、凭据和 Temporal 部署拓扑。"""
import json
import re
import subprocess
import unittest
from pathlib import Path

import yaml


K8S = Path(__file__).resolve().parents[2]


def render(chart, *options):
    manifests = subprocess.check_output(
        ["helm", "template", chart, str(K8S / chart), "-n", f"dev-{chart}", *options], text=True,
    )
    return {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(manifests) if o}


def config(docs, service):
    return yaml.safe_load(docs["ConfigMap", service + "-config"]["data"]["config.yaml"])


class TaskChartTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        examples = K8S / "examples"
        cls.shared = render("shared", "-f", str(examples / "task-shared-values.yaml"))
        cls.base = render("base", "-f", str(examples / "base-values.yaml"),
                          "-f", str(examples / "task-base-values.yaml"))

    def test_listener_routes_match_public_contract(self):
        data = self.shared["ConfigMap", "shared-routes"]["data"]
        rules = {r["id"]: r for r in json.loads(data["apply.json"])["rules"]}
        ports = self.shared["Service", "shared-task"]["spec"]["ports"]
        self.assertEqual({p["name"]: p["port"] for p in ports}, {"grpc": 10107, "manage": 11107, "portal": 12107})
        api = K8S.parents[1] / "backend/api/shared/task/v1"
        paths = {path for src in api.glob("*service.proto") for path in
                 re.findall(r'(?:get|post|put|delete|patch)\s*:\s*"([^"]+)"', src.read_text())}
        for role, host, port in (("manage", "staff", 11107), ("portal", "member", 12107)):
            route = rules[f"shared-task-{role}"]["value"]
            prefix = f"/api/shared/task/{role}/"
            expected = {p for p in paths if p.startswith(prefix)} - {prefix + "health"}
            self.assertTrue(expected)
            self.assertCountEqual(route["uris"], expected)
            self.assertEqual(route["hosts"], [host + ".dev.example.com"])
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            rewrite = route["plugins"]["proxy-rewrite"]
            self.assertNotIn("regex_uri", rewrite)
            dropped = rewrite["headers"]["remove"]
            for name in ("Staff-Id", "Service-Id", "Member-Id", "User-Id"):
                self.assertIn("X-Md-Global-" + name, dropped)
            self.assertEqual("X-Md-Global-Identity" in dropped, role == "manage")
            if role == "portal":
                self.assertTrue(all(path.startswith(prefix + "my/") for path in expected))
        self.assertNotIn("shared-task-grpc", rules)

    def test_credentials_and_consumer_permissions(self):
        for service in ("shared-member", "shared-operations", "shared-task"):
            cfg = config(self.shared, service)
            self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
            self.assertNotIn("portalAuth", cfg)
            pod = self.shared["Deployment", service]["spec"]["template"]["spec"]
            self.assertFalse(pod["automountServiceAccountToken"])
            secrets = [v["secret"]["secretName"] for v in pod["volumes"] if "secret" in v]
            self.assertEqual(secrets, [service + "-runtime"])
            mounts = [v for v in pod["containers"][0]["volumeMounts"] if v["name"] == "credentials"]
            self.assertTrue(all(v["readOnly"] for v in mounts))
            self.assertIn("/run/service-secret", [v["mountPath"] for v in mounts])
            self.assertNotIn("secret", cfg.get("data", {}))
            self.assertNotIn("authCodeToken", cfg.get("extra", {}))
        member = config(self.shared, "shared-member")["extra"]
        self.assertEqual(member["allowedMemberIDCallers"], ["shared-operations"])
        self.assertCountEqual(member["allowedMemberValidationCallers"], ["shared-task", "shared-operations"])
        self.assertNotIn("allowedUnmaskCallers", member)
        task = config(self.shared, "shared-task")
        self.assertTrue(task["data"]["noCreateSchema"])
        self.assertEqual(task["extra"]["flows"], [])
        self.assertEqual(task["workflow"], config(self.base, "base-workflow")["workflow"])
        self.assertIn("shared-task", config(self.base, "base-workflow")["extra"]["runtimeCallers"])
        im = config(self.base, "base-im")["extra"]
        self.assertIn("shared-task", im["notifyCallers"])
        self.assertNotIn("shared-task", im.get("crossTenantNotifyCallers", []))
        self.assertNotIn("secret", im["openim"])

    def test_service_addresses_and_ingress(self):
        operations = config(self.shared, "shared-operations")
        self.assertEqual(operations["services"]["shared-task"], "shared-task.dev-shared.svc.cluster.local:10107")
        task = config(self.shared, "shared-task")
        self.assertEqual(task["services"]["shared-member"], "shared-member.dev-shared.svc.cluster.local:10114")
        for destination, port in (("base-iam", 10006), ("base-tenant", 10017), ("base-audit", 10012),
                                  ("base-workflow", 10010), ("base-im", 10018)):
            self.assertEqual(task["services"][destination], f"{destination}.dev-base.svc.cluster.local:{port}")
            policy = self.base["NetworkPolicy", destination]["spec"]
            incoming = [rule for rule in policy["ingress"] if any(
                peer.get("namespaceSelector", {}).get("matchLabels", {}).get("kubernetes.io/metadata.name") == "dev-shared"
                for peer in rule["from"])]
            expected = {
                "base-iam": [{"shared-member", "shared-task", "shared-operations"}, {"shared-ai", "shared-studio"}],
                "base-audit": [{"shared-member", "shared-task", "shared-operations"}, {"shared-ai", "shared-studio"}],
                "base-tenant": [{"shared-task", "shared-operations"}, {"shared-studio"}],
            }.get(destination, [{"shared-task"}])
            actual = []
            for rule in incoming:
                self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": port}])
                peer, = rule["from"]
                selector = peer["podSelector"]
                if destination in ("base-workflow", "base-im"):
                    actual.append({selector["matchLabels"]["app.kubernetes.io/name"]})
                else:
                    expr, = selector["matchExpressions"]
                    self.assertEqual((expr["key"], expr["operator"]), ("app.kubernetes.io/name", "In"))
                    actual.append(set(expr["values"]))
            self.assertCountEqual(actual, expected)

    def test_task_examples_keep_member_access_independent_of_template_sharing(self):
        example = K8S.parents[1] / "backend/shared/task/configs/examples/zz-deployment.yaml.example"
        for cfg, tenant in ((config(self.shared, "shared-task"), "example-school"),
                            (yaml.safe_load(example.read_text()), "school")):
            with self.subTest(tenant=tenant):
                extra = cfg["extra"]
                self.assertNotIn("officialTenantID", extra)
                self.assertEqual(extra["memberTenants"], [tenant])
                self.assertEqual(extra["memberDispatchTenants"], [tenant])

    def test_task_ingress_separates_grpc_and_public_ports(self):
        manifest = yaml.safe_load((K8S / "examples/task-ingress.yaml").read_text())
        self.assertEqual(manifest["metadata"]["namespace"], "dev-shared")
        self.assertEqual(manifest["spec"]["podSelector"]["matchLabels"]["app.kubernetes.io/name"], "shared-task")
        source, gateway = manifest["spec"]["ingress"]
        self.assertEqual(source["from"], [{"podSelector": {"matchLabels": {"app.kubernetes.io/name": "shared-operations"}}}])
        self.assertEqual(source["ports"], [{"protocol": "TCP", "port": 10107}])
        self.assertEqual(gateway["from"][0]["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"], "gateway")
        self.assertCountEqual([port["port"] for port in gateway["ports"]], [11107, 12107])

    def test_standalone_operations_retains_pending_records(self):
        docs = render("shared", "--set", "gateway.managed=false,services.operations.enabled=true",
                      "--set", "services.operations.image=shared-operations:test")
        self.assertNotIn("shared-task", config(docs, "shared-operations")["services"])
