"""用 Helm 核对交易证书、内网地址和实际入站范围。"""
import json
import subprocess
import unittest
from pathlib import Path

import yaml

CHART = Path(__file__).resolve().parents[1]
SERVICES = ("catalog", "payment", "trade", "fulfillment")
APP = "app.kubernetes.io/name"
INSTANCE = "app.kubernetes.io/instance"
NS = "kubernetes.io/metadata.name"


def render(names=SERVICES, **patch):
    values = {
        "gateway": {"managed": False, "namespace": "edge"},
        "clusterDomain": "cluster.example",
        "baseNamespace": "core",
        "redis": {"address": "redis:6379", "db": 9},
        "services": {name: {"enabled": True, "image": "example:test"} for name in names},
        **patch,
    }
    return subprocess.run(
        ["helm", "template", "shop", str(CHART), "-n", "sandbox-shared", "-f", "-"],
        input=json.dumps(values), text=True, capture_output=True, check=False,
    )


def objects(*args, **kwargs):
    result = render(*args, **kwargs)
    if result.returncode:
        raise AssertionError(result.stderr)
    return {(x["kind"], x["metadata"]["name"]): x for x in yaml.safe_load_all(result.stdout) if x}


def config(docs, name):
    return yaml.safe_load(docs["ConfigMap", f"shared-{name}-config"]["data"]["config.yaml"])


class CommerceChartTest(unittest.TestCase):
    def test_purchase_and_regular_trade_boundary(self):
        for purchase, commerce in ((True, False), (False, True), (False, False)):
            with self.subTest(purchase=purchase, commerce=commerce):
                docs = objects(subscriptionPurchase={"enabled": purchase}, commerce={"enabled": commerce})
                self.assertEqual({name for kind, name in docs if kind == "NetworkPolicy"},
                                 {f"shared-{name}-commerce-ingress" for name in SERVICES})
                for name, grpc in [("catalog", 10116), ("payment", 10111), ("trade", 10117), ("fulfillment", 10118)]:
                    policy = docs["NetworkPolicy", f"shared-{name}-commerce-ingress"]["spec"]
                    pod = docs["Deployment", "shared-" + name]["spec"]["template"]
                    self.assertEqual(policy["podSelector"], {"matchLabels": pod["metadata"]["labels"]})
                    offsets = (1000,) if name == "fulfillment" else (1000, 2000)
                    rules = [{
                        "from": [{"namespaceSelector": {"matchLabels": {NS: "edge"}}}],
                        "ports": [{"protocol": "TCP", "port": grpc + offset} for offset in offsets],
                    }]
                    if name != "trade":
                        rules.append({
                            "from": [{"podSelector": {"matchLabels": {APP: "shared-trade", INSTANCE: "shop"}}}],
                            "ports": [{"protocol": "TCP", "port": grpc}],
                        })
                        self.assertIn({"name": "OIPIVOT_REQUIRE_GRPC_MTLS", "value": "true"},
                                      pod["spec"]["containers"][0]["env"])
                    if name == "catalog":
                        rules[-1]["from"].append({"podSelector": {"matchLabels": {APP: "shared-payment", INSTANCE: "shop"}}})
                        rules[-1]["from"].append({"podSelector": {"matchLabels": {APP: "shared-fulfillment", INSTANCE: "shop"}}})
                    self.assertEqual(policy["ingress"], rules)
                    cfg = config(docs, name)
                    self.assertEqual("base-subscription-commerce" in cfg["services"], purchase and name != "payment")
                    self.assertEqual("base-subscription" in cfg["services"], name != "fulfillment")
                    if purchase and name != "payment":
                        self.assertEqual(cfg["services"]["base-subscription-commerce"],
                                         "base-subscription.core.svc.cluster.example:13011")
                payment = config(docs, "payment")
                self.assertEqual(payment["services"]["shared-catalog"], "shared-catalog.sandbox-shared.svc.cluster.example:10116")
                self.assertEqual(payment["extra"]["commerceTLS"], {
                    "certFile": "/run/service-secret/catalog-client.crt",
                    "keyFile": "/run/service-secret/catalog-client.key",
                    "caFile": "/run/service-secret/catalog-ca.crt",
                    "serverNames": {"shared-catalog": "shared-catalog"},
                })
                trade = config(docs, "trade")
                self.assertEqual(trade["services"]["shared-fulfillment"],
                                 "shared-fulfillment.sandbox-shared.svc.cluster.example:10118")
                self.assertEqual(trade["extra"]["commerceTLS"]["serverNames"],
                                 {"shared-payment": "shared-payment", "shared-catalog": "shared-catalog"})
                self.assertEqual(trade["extra"]["fulfillmentTLS"], {
                    "caFile": "/run/service-secret/fulfillment-ca.crt",
                    "certFile": "/run/service-secret/fulfillment-client.crt",
                    "keyFile": "/run/service-secret/fulfillment-client.key",
                    "serverNames": {"shared-fulfillment": "shared-fulfillment"},
                })

    def test_fulfillment_workbench_is_default(self):
        worker = {"enabled": True, "image": "work:test"}
        catalog = {"enabled": True, "image": "catalog:test"}
        services = {"fulfillment": worker, "catalog": catalog}
        self.assertNotEqual(render(services={"fulfillment": worker}).returncode, 0)
        worker["config"] = {"server": {"httpManage": {"addr": "0.0.0.0:13118"}}}
        self.assertNotEqual(render(services=services).returncode, 0)
        del worker["config"]
        docs = objects(services=services, gateway={"managed": True, "namespace": "edge",
                                                   "manageHost": "employees.test", "portalHost": "members.test"})
        cfg = config(docs, "fulfillment")
        self.assertEqual(set(cfg["services"]), {"base-audit", "base-iam", "base-tenant", "shared-catalog"})
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        self.assertNotIn("tenantValidity", cfg)
        self.assertIn("mtls", cfg["server"]["grpc"])
        self.assertEqual(cfg["server"]["httpManage"]["addr"], "0.0.0.0:11118")
        self.assertEqual(cfg["extra"]["commerceTLS"], {
            "certFile": "/run/service-secret/catalog-client.crt", "keyFile": "/run/service-secret/catalog-client.key",
            "caFile": "/run/service-secret/catalog-ca.crt", "serverNames": {"shared-catalog": "shared-catalog"},
        })
        self.assertIn("mtls", config(docs, "catalog")["server"]["grpc"])
        callers = docs["NetworkPolicy", "shared-catalog-commerce-ingress"]["spec"]["ingress"][-1]["from"]
        self.assertEqual(callers, [{"podSelector": {"matchLabels": {APP: "shared-fulfillment", INSTANCE: "shop"}}}])
        employee, internal = docs["NetworkPolicy", "shared-fulfillment-commerce-ingress"]["spec"]["ingress"]
        self.assertEqual(employee, {"from": [{"namespaceSelector": {"matchLabels": {NS: "edge"}}}],
                                    "ports": [{"protocol": "TCP", "port": 11118}]})
        self.assertEqual(internal, {"from": [{"podSelector": {"matchLabels": {APP: "shared-trade", INSTANCE: "shop"}}}],
                                    "ports": [{"protocol": "TCP", "port": 10118}]})
        routes = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        rule, = [r for r in routes if r["enabled"] and r["id"].startswith("shared-fulfillment")]
        self.assertEqual(rule["id"], "shared-fulfillment-manage")
        self.assertEqual(rule["value"]["methods"], ["POST"])
        self.assertEqual(rule["value"]["hosts"], ["employees.test"])
        self.assertEqual(rule["value"]["upstream"]["nodes"][0]["port"], 11118)
        paths = {"/api/shared/fulfillment/manage/work/" + p for p in ("shops", "list", "detail", "start", "submit")}
        self.assertEqual(set(rule["value"]["uris"]), paths)
        for name in ("nginx.conf.template", "site.local.conf"):
            nginx = (CHART.parents[1] / "docker/tenant-web" / name).read_text()
            rule, = [line.strip() for line in nginx.splitlines() if line.strip().startswith("location ~ ^/api/shared/fulfillment/")]
            self.assertEqual(rule, "location ~ ^/api/shared/fulfillment/manage/work/(?:detail|list|shops|start|submit)$ {")
            block = nginx.split(rule)[1].split("proxy_pass")[0]
            self.assertIn("limit_except POST", block)
            self.assertIn("shared-fulfillment:11118;", block)

    def test_inventory_single_owner_adjustment_is_opt_in(self):
        services = {key: {"enabled": True, "image": "example:test"} for key in ("inventory", "catalog")}
        off = config(objects(services=services), "inventory")
        self.assertNotIn("singleOwnerAdjustment", off["extra"])
        limits = {"perEventLimit": 3, "dailyLimit": 5}
        services["inventory"]["config"] = {"extra": {"singleOwnerAdjustment": limits}}
        on = config(objects(services=services), "inventory")
        self.assertEqual(on["extra"]["singleOwnerAdjustment"], limits)
        self.assertEqual(on["extra"]["commerceTLS"], off["extra"]["commerceTLS"])
        self.assertEqual(on["server"], off["server"])

    def test_inventory_staff_and_trade_are_isolated(self):
        docs = objects(["catalog", "inventory"], commerce=None)
        server = config(docs, "catalog")["server"]["grpc"]["mtls"]
        self.assertEqual(server["clientCAFile"], "/run/service-secret/ca.crt")
        cfg = config(docs, "inventory")
        self.assertEqual(cfg["server"]["grpc"], {
            "addr": "0.0.0.0:10119", "timeout": "10s",
            "mtls": {"certFile": "/run/service-secret/service.crt", "keyFile": "/run/service-secret/service.key",
                     "clientCAFile": "/run/service-secret/ca.crt"},
        })
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        self.assertEqual(set(cfg["services"]), {"base-iam", "base-tenant", "base-audit", "base-subscription", "base-static", "shared-catalog"})
        self.assertEqual(cfg["services"]["base-static"], "base-static.core.svc.cluster.example:10004")
        self.assertEqual(cfg["services"]["shared-catalog"], "shared-catalog.sandbox-shared.svc.cluster.example:10116")
        self.assertEqual(cfg["extra"]["commerceTLS"], {
            "certFile": "/run/service-secret/catalog-client.crt",
            "keyFile": "/run/service-secret/catalog-client.key",
            "caFile": "/run/service-secret/catalog-ca.crt",
            "serverNames": {"shared-catalog": "shared-catalog"},
        })
        self.assertEqual(docs["Service", "shared-inventory"]["spec"]["ports"],
                         [{"name": "grpc", "port": 10119, "targetPort": "grpc"},
                          {"name": "manage", "port": 11119, "targetPort": "manage"}])
        container, = docs["Deployment", "shared-inventory"]["spec"]["template"]["spec"]["containers"]
        for phase in ("startupProbe", "readinessProbe"):
            self.assertEqual(container[phase]["tcpSocket"]["port"], "grpc")
        self.assertIn({"name": "OIPIVOT_REQUIRE_GRPC_MTLS", "value": "true"}, container["env"])
        rule, internal = docs["NetworkPolicy", "shared-inventory-commerce-ingress"]["spec"]["ingress"]
        self.assertEqual(internal, {"ports": [{"protocol": "TCP", "port": 10119}],
                                    "from": [{"podSelector": {"matchLabels": {INSTANCE: "shop", APP: caller}}}
                                             for caller in ("shared-trade", "shared-fulfillment")]})
        self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": 11119}])
        self.assertEqual(set(rule["from"][0]), {"namespaceSelector"})
        for names in (["catalog", "inventory"], ["catalog", "inventory", "fulfillment"], [*SERVICES, "inventory"]):
            docs = objects(names, commerce=None)
            policy = docs["NetworkPolicy", "shared-catalog-commerce-ingress"]["spec"]["ingress"]
            self.assertEqual(policy[-1]["ports"], [{"protocol": "TCP", "port": 10116}])
            clients = {p["podSelector"]["matchLabels"][APP] for p in policy[-1]["from"]}
            expected = {"shared-inventory"}
            if "trade" in names:
                expected |= {"shared-trade", "shared-payment"}
            if "fulfillment" in names:
                expected.add("shared-fulfillment")
            self.assertEqual(clients, expected)
        result = render(["inventory"])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("shared-catalog", result.stderr)
        external = objects(services={"inventory": {"enabled": True, "image": "example:test",
                                                   "config": {"services": {"shared-catalog": "external:10116"}}}})
        self.assertEqual(config(external, "inventory")["services"]["shared-catalog"], "external:10116")

    def test_standalone_fulfillment_and_unmanaged_deployments(self):
        docs = objects(["catalog", "fulfillment"], commerce=None)
        policy = docs["NetworkPolicy", "shared-fulfillment-commerce-ingress"]["spec"]
        employee, rule = policy["ingress"]
        self.assertEqual(employee["ports"], [{"protocol": "TCP", "port": 11118}])
        self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": 10118}])
        self.assertEqual(rule["from"], [{"podSelector": {"matchLabels": {APP: "shared-trade", INSTANCE: "shop"}}}])
        self.assertIn(("NetworkPolicy", "shared-catalog-commerce-ingress"), docs)
        self.assertIn("grpc", config(docs, "catalog")["server"])
        self.assertIn("shared-catalog", config(docs, "fulfillment")["services"])
        docs = objects(["catalog", "trade", "payment"], commerce=None)
        self.assertFalse(any(kind == "NetworkPolicy" for kind, _ in docs))
        self.assertNotIn("grpc", config(docs, "catalog")["server"])
        self.assertNotIn("shared-catalog", config(docs, "payment")["services"])
        self.assertNotIn("commerceTLS", config(docs, "payment").get("extra", {}))
        self.assertNotIn("fulfillmentTLS", config(docs, "trade").get("extra", {}))

    def test_manual_grpc_grants_only_add_one_peer_and_port(self):
        examples = CHART.parent / "examples"
        for target, filename, namespace, release, caller in (
            ("payment", "payment-owner-ingress.yaml", "dev-business", "sales", "business-sales"),
            ("fulfillment", "fulfillment-external-trade-ingress.yaml", "dev-shared", "checkout", "shared-trade"),
        ):
            with self.subTest(target=target):
                docs = objects([target, "catalog"] if target == "fulfillment" else [target], commerce={"enabled": True})
                name = "shared-" + target
                managed = docs["NetworkPolicy", name + "-commerce-ingress"]
                ports = docs["Service", name]["spec"]["ports"]
                grpc, = [p["port"] for p in ports if p["name"] == "grpc"]
                policy, = yaml.safe_load_all((examples / filename).read_text())
                self.assertEqual(policy["kind"], "NetworkPolicy")
                self.assertEqual(policy["metadata"]["namespace"], "dev-shared")
                self.assertNotIn(("NetworkPolicy", policy["metadata"]["name"]), docs)
                self.assertEqual(policy["spec"], {
                    "podSelector": managed["spec"]["podSelector"],
                    "policyTypes": ["Ingress"],
                    "ingress": [{
                        "from": [{
                            "namespaceSelector": {"matchLabels": {NS: namespace}},
                            "podSelector": {"matchLabels": {APP: caller, INSTANCE: release}},
                        }],
                        "ports": [{"protocol": "TCP", "port": grpc}],
                    }],
                })

    def test_custom_credentials_and_dependency(self):
        custom = {"certFile": "/cert/sender", "keyFile": "/cert/private", "caFile": "/cert/root",
                  "serverNames": {"shared-fulfillment": "private.target"}}
        svc = {name: {"enabled": True, "image": "example:test"} for name in SERVICES if name != "fulfillment"}
        svc["trade"]["config"] = {"extra": {"fulfillmentTLS": custom},
                                  "services": {"shared-fulfillment": "custom:10118"}}
        docs = objects(services=svc, commerce={"enabled": True})
        self.assertEqual(config(docs, "trade")["extra"]["fulfillmentTLS"], custom)
        self.assertEqual(config(docs, "trade")["services"]["shared-fulfillment"], "custom:10118")
        del svc["trade"]["config"]["extra"]["fulfillmentTLS"]["keyFile"]
        result = render(services=svc, commerce={"enabled": True})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("fulfillmentTLS", result.stderr)
        result = render(["catalog", "payment", "trade"], commerce={"enabled": True})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("shared-fulfillment", result.stderr)
        result = render(commerce={"enabled": "false"})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("commerce.enabled", result.stderr)

    def test_existing_global_client_keeps_precedence_over_generated_defaults(self):
        current = {"certFile": "/cert/client", "keyFile": "/cert/private", "caFile": "/cert/root"}
        svc = {name: {"enabled": True, "image": "example:test"} for name in SERVICES}
        svc["trade"]["config"] = {"grpcClientTLS": current}
        docs = objects(services=svc, subscriptionPurchase={"enabled": True})
        trade = config(docs, "trade")
        self.assertEqual(trade["grpcClientTLS"], current)
        self.assertNotIn("commerceTLS", trade["extra"])
        self.assertNotIn("fulfillmentTLS", trade["extra"])
        self.assertNotIn("sellerScopes", trade["extra"])
        self.assertEqual(trade["extra"]["subscriptionTLS"]["serverNames"], {"base-subscription": "base-subscription"})
