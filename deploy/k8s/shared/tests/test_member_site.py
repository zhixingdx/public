"""核对成员站的跨命名空间依赖、可选业务及统一入口隔离。"""
import json
import re
import subprocess
import unittest
from pathlib import Path

import yaml

K8S = Path(__file__).resolve().parents[2]
BASE = yaml.safe_load((K8S / "base/catalog.yaml").read_text())
SHARED = yaml.safe_load((K8S / "shared/catalog.yaml").read_text())
CORE = {"frontend", "member"}
PORTAL = CORE | {
    "ai", "approval", "assessment", "calendar", "cart", "promotion", "aftersale", "invoice", "catalog", "content", "elearning",
    "operations", "project", "studio", "task", "trade",
}


def render(chart, values):
    return subprocess.run(
        ["helm", "template", chart, str(K8S / chart), "-n", "test-" + chart, "-f", "-"],
        input=json.dumps(values), text=True, capture_output=True, check=False,
    )


def documents(chart, values):
    result = render(chart, values)
    if result.returncode:
        raise AssertionError(result.stderr)
    return {(x["kind"], x["metadata"]["name"]): x for x in yaml.safe_load_all(result.stdout) if x}


def config(docs, name):
    return yaml.safe_load(docs["ConfigMap", name + "-config"]["data"]["config.yaml"])


class MemberSiteTest(unittest.TestCase):
    def test_ai_knowledge_routes_are_consumer_only(self):
        manifest = yaml.safe_load((K8S / "shared/http-routes.yaml").read_text())
        paths = manifest["ai"]["manage"]["paths"]
        prefixes = ("doc/", "metadataSchema/", "libraryCategory/", "library/", "agent/library/")
        consumers = [path for path in paths if path.startswith(prefixes)]
        source = (K8S.parents[1] / "backend/api/shared/ai/v1/plus_service.proto").read_text()
        routes = re.findall(r'post:\s*"/api/shared/ai/manage/([^"]+)"', source)
        self.assertCountEqual(consumers, [route for route in routes if route.startswith(prefixes)])
        self.assertCountEqual(consumers, ["library/accessible", "library/retrieve",
                                         "agent/library/bind", "agent/library/unbind", "agent/library/list"])

    def test_member_site_uses_configured_directory_and_keeps_portal(self):
        frontend = {"extra": {"siteDomainSuffix": "members.example.org", "domains": {"alias.example.org": "abc"}}}
        values = {
            "baseNamespace": "core", "clusterDomain": "test.lan",
            "gateway": {"portalHost": "portal.example.org"},
            "services": {"frontend": {"enabled": True, "config": frontend}, "member": {"enabled": True}},
            "redis": {"address": "redis:6379"},
        }
        docs = documents("shared", values)
        cfg = config(docs, "shared-frontend")
        self.assertEqual(cfg["extra"], frontend["extra"])
        self.assertEqual(cfg["services"]["base-tenant"], "base-tenant.core.svc.test.lan:10017")
        self.assertEqual(cfg["services"]["shared-member"], "shared-member.test-shared.svc.test.lan:10114")
        self.assertNotIn("base-subscription-commerce", cfg["services"])
        routes = docs["ConfigMap", "shared-routes"]["data"]["apply.json"]
        self.assertNotIn("members.example.org", routes)
        active = {x["id"] for x in json.loads(routes)["rules"] if x["enabled"]}
        self.assertEqual(active, {"shared-member-portal", "shared-frontend-portal"})
        frontend["services"] = {"base-tenant": "tenant.custom:10017", "shared-member": "member.custom:10114"}
        docs = documents("shared", values)
        self.assertEqual(docs["ConfigMap", "shared-routes"]["data"]["apply.json"], routes)
        actual = config(docs, "shared-frontend")["services"]
        for name, address in frontend["services"].items():
            self.assertEqual(actual[name], address)
        for name in ("base-tenant", "shared-member"):
            frontend["services"] = {name: " "}
            self.assertNotEqual(render("shared", values).returncode, 0)
        del frontend["services"]
        for suffix in ("Tenant.example", "https://members.example.org", "*.example.org", "127.0.0.1", "example"):
            frontend["extra"]["siteDomainSuffix"] = suffix
            self.assertNotEqual(render("shared", values).returncode, 0, suffix)

    def test_member_site_ingress_is_explicit_and_composes_with_commerce(self):
        values = yaml.safe_load((K8S / "examples/base-values.yaml").read_text())
        values["sharedNamespace"] = "sites"
        values["gateway"]["managed"] = False
        values["services"]["tenant"]["config"] = {"extra": {"siteDomainSuffix": "staff.example.org"}}
        prior = {"from": [{"podSelector": {"matchLabels": {"app": "prior"}}}], "ports": [{"port": 10017}]}
        values["services"]["tenant"]["extraIngress"] = [prior]
        for enabled, commerce in ((False, False), (True, False), (True, True)):
            with self.subTest(enabled=enabled, commerce=commerce):
                values["memberSite"] = {"enabled": True} if enabled else None
                values["commerce"] = {"enabled": commerce}
                values["services"]["payment"] = {"enabled": commerce, "image": "example:test"}
                docs = documents("base", values)
                self.assertEqual(config(docs, "base-tenant")["extra"]["siteDomainSuffix"], "staff.example.org")
                self.assertIn(prior, docs["NetworkPolicy", "base-tenant"]["spec"]["ingress"])
                observed = {}
                for (kind, target), doc in docs.items():
                    if kind != "NetworkPolicy" or target == "base-subscription":
                        continue
                    for rule in doc["spec"]["ingress"]:
                        for peer in rule["from"]:
                            if peer.get("namespaceSelector", {}).get("matchLabels", {}).get("kubernetes.io/metadata.name") != "sites":
                                continue
                            port, = rule["ports"]
                            expression, = peer["podSelector"]["matchExpressions"]
                            self.assertEqual((expression["key"], expression["operator"]), ("app.kubernetes.io/name", "In"))
                            self.assertNotIn((target, port["port"]), observed)
                            observed[target, port["port"]] = set(expression["values"])
                clients = set(CORE) if enabled else set()
                if commerce:
                    clients.update(("catalog", "cart", "promotion", "aftersale", "invoice", "finance", "trade", "fulfillment", "inventory"))
                # 知识服务的直接依赖与成员站和商业入口合并，保留各自的来源名单。
                clients.update(source.removeprefix("shared-") for source in values["services"]["knowledge"]["sharedClients"])
                storage_clients = {"shared-" + name for name, spec in SHARED.items()
                                   if "base-static" in spec.get("dependencies", {})}
                expected = {
                    ("base-static", 10004): storage_clients,
                    ("base-model", 10021): {"shared-ai"},
                    ("base-eval", 10022): {"shared-ai"},
                }
                for service in clients:
                    for dep, port in SHARED[service]["dependencies"].items():
                        # 通行证是独立可选能力，本站密码登录不需要它。
                        if dep.startswith("shared-") or dep == "base-user":
                            continue
                        expected.setdefault((dep, port), set()).add("shared-" + service)
                self.assertEqual(observed, expected)
                self.assertNotIn(("base-user", 10007), observed)

    def test_optional_model_transport(self):
        values = {"gateway": {"managed": False}, "redis": {"address": "redis:6379"},
                  "services": {"ai": {"enabled": True, "image": "example:test"}}}
        cfg = config(documents("shared", values), "shared-ai")
        self.assertNotIn("base-model", cfg["services"])
        self.assertNotIn("modelTLS", cfg["extra"])
        values["model"] = {"enabled": True}
        cfg = config(documents("shared", values), "shared-ai")
        self.assertEqual(cfg["services"]["base-model"], "base-model.test-base.svc.cluster.local:10021")
        self.assertEqual(cfg["extra"]["modelTLS"], {
            "serverName": "base-model", "certFile": "/run/service-secret/model.crt",
            "keyFile": "/run/service-secret/model.key", "caFile": "/run/service-secret/model-ca.crt",
        })

    def test_portal_dependencies_and_secret_mounts(self):
        proxy = (K8S.parent / "docker/member-web/nginx.conf.template").read_text()
        self.assertEqual(set(re.findall(r"/api/shared/([a-z]+)/portal/", proxy)), PORTAL)
        values = {"gateway": {"managed": False}, "redis": {"address": "redis:6379"},
                  "services": {key: {"enabled": True, "image": "example:test"} for key in PORTAL}}
        values["services"]["cart"]["config"] = {"services": {"base-audit-accounts": "accounts:10012"}}
        values["services"]["promotion"]["config"] = {"services": {"base-audit-accounts": "accounts:10012"}}
        docs = documents("shared", values)
        allowed = yaml.safe_load((K8S / "base/values.yaml").read_text())["services"]["subscription"]["config"]["tenantValidity"]["allowedIssuers"]
        for key in PORTAL:
            name = "shared-" + key
            cfg = config(docs, name)
            self.assertIn(name, allowed)
            self.assertEqual(cfg["services"]["base-subscription"], "base-subscription.test-base.svc.cluster.local:10011")
            self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
            self.assertIn("base-audit", cfg["services"])
            if key != "member":
                self.assertIn("shared-member", cfg["services"])
            for dep, port in SHARED[key]["dependencies"].items():
                scope, service = dep.split("-", 1)
                listener = "project" if (key, dep) == ("project", "shared-ai") else "grpc"
                self.assertEqual((BASE if scope == "base" else SHARED)[service]["ports"][listener], port)
                self.assertEqual(cfg["services"][dep], f"{dep}.test-{scope}.svc.cluster.local:{port}")
            self.assertNotIn("secret", cfg.get("data", {}))
            self.assertNotIn("authCodeToken", cfg.get("extra", {}))
            pod = docs["Deployment", name]["spec"]["template"]["spec"]
            self.assertIn({"name": "credentials", "secret": {"secretName": name + "-runtime"}}, pod["volumes"])
