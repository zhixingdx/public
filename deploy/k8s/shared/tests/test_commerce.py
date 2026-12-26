"""用 Helm 核对交易证书、内网地址和实际入站范围。"""
import json
import re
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
    def test_finance_routes_match_staff_contract(self):
        docs = objects((*SERVICES, "invoice", "finance"),
                       gateway={"managed": True, "manageHost": "manage.test", "portalHost": "member.test"})
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        active = {r["id"]: r["value"] for r in rules if r["enabled"] and r["id"].startswith("shared-finance")}
        self.assertEqual(set(active), {"shared-finance-manage"})
        route = active["shared-finance-manage"]
        self.assertEqual(route["methods"], ["POST"])
        self.assertEqual(route["hosts"], ["manage.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 11124)
        for key in ("Staff-Id", "Service-Id", "Identity"):
            self.assertIn("X-Md-Global-" + key, route["plugins"]["proxy-rewrite"]["headers"]["remove"])
        root = CHART.parents[2]
        proto = (root / "backend/api/shared/finance/v1/plus_service.proto").read_text()
        paths = re.findall(r'post\s*:\s*"([^"]+)"', proto)
        self.assertEqual(len(paths), 35)
        self.assertCountEqual(route["uris"], paths)
        self.assertNotIn("shared-finance", (CHART.parent / "web/staff-http.yaml").read_text())
        self.assertNotIn("shared-finance", (root / "deploy/docker/member-web/nginx.conf.template").read_text())

    def test_finance_is_staff_only_and_requires_five_independent_clients(self):
        self.assertIn("财务依赖", render(("finance",)).stderr)
        services = {s: {"enabled": True, "image": "example:test"} for s in (*SERVICES, "invoice", "finance")}
        docs = objects(services=services)
        cfg = config(docs, "finance")
        self.assertEqual(cfg["manageAuth"]["type"], "iam")
        self.assertNotIn("portalAuth", cfg)
        self.assertFalse(cfg["manageAuth"].get("tenantID"))
        ingress, = docs["NetworkPolicy", "shared-finance-commerce-ingress"]["spec"]["ingress"]
        self.assertEqual([x["port"] for x in ingress["ports"]], [11124])
        for target in (*SERVICES, "invoice"):
            name = "shared-" + target
            tls = cfg["extra"][target + "TLS"]
            self.assertEqual(tls["serverNames"], {name: name})
            self.assertEqual(tls["keyFile"], f"/run/service-secret/{target}-client.key")
            self.assertTrue(config(docs, target)["server"]["grpc"]["mtls"]["clientCAFile"])
            policy = docs["NetworkPolicy", name + "-commerce-ingress"]["spec"]["ingress"]
            self.assertTrue(any(src.get("podSelector", {}).get("matchLabels", {}).get(APP) == "shared-finance"
                                for rule in policy for src in rule.get("from", [])), target)
        services["finance"]["config"] = {"extra": {"tradeTLS": {}}}
        self.assertIn("tradeTLS", render(services=services).stderr)
        services["finance"]["config"] = {"data": {"secret": "private"}}
        self.assertIn("运行时 Secret", render(services=services).stderr)

    def test_invoice_clients_and_service_boundaries(self):
        self.assertIn("发票依赖交易", render(("invoice",)).stderr)
        services = {s: {"enabled": True, "image": "example:test"} for s in (*SERVICES, "invoice", "aftersale")}
        docs = objects(services=services)
        cfg = config(docs, "invoice")
        for target in ("trade", "catalog"):
            name = "shared-" + target
            self.assertEqual(cfg["extra"][target + "TLS"]["serverNames"], {name: name})
            self.assertTrue(config(docs, target)["server"]["grpc"]["mtls"]["clientCAFile"])
            ingress = docs["NetworkPolicy", name + "-commerce-ingress"]["spec"]["ingress"]
            self.assertTrue(any(source.get("podSelector", {}).get("matchLabels", {}).get(APP) == "shared-invoice"
                                for row in ingress for source in row["from"]))
        self.assertTrue(cfg["workflow"]["hostPort"])
        ingress = docs["NetworkPolicy", "shared-invoice-commerce-ingress"]["spec"]["ingress"]
        self.assertEqual({p["port"] for row in ingress for p in row["ports"]}, {11123, 12123})
        services["invoice"]["memberSite"] = {"tenantID": "other", "realm": "default"}
        self.assertIn("同一成员站", render(services=services).stderr)

    def test_aftersale_client_and_trade_inbound_boundary(self):
        self.assertIn("售后依赖交易", render(("aftersale",)).stderr)
        services = {s: {"enabled": True, "image": "example:test"} for s in (*SERVICES, "aftersale")}
        docs = objects(services=services)
        cfg = config(docs, "aftersale")
        self.assertEqual(cfg["extra"]["tradeTLS"]["serverNames"], {"shared-trade": "shared-trade"})
        self.assertEqual(cfg["services"]["shared-trade"], "shared-trade.sandbox-shared.svc.cluster.example:10117")
        self.assertTrue(config(docs, "trade")["server"]["grpc"]["mtls"]["clientCAFile"])
        self.assertTrue(cfg["workflow"]["hostPort"])
        ingress = docs["NetworkPolicy", "shared-trade-commerce-ingress"]["spec"]["ingress"]
        self.assertEqual([row["from"] for row in ingress if any(p["port"] == 10117 for p in row["ports"])],
                         [[{"podSelector": {"matchLabels": {INSTANCE: "shop", APP: "shared-aftersale"}}}]])
        ingress = docs["NetworkPolicy", "shared-aftersale-commerce-ingress"]["spec"]["ingress"]
        self.assertEqual({p["port"] for row in ingress for p in row["ports"]}, {11122, 12122})
        services["aftersale"]["memberSite"] = {"tenantID": "other", "realm": "default"}
        self.assertIn("同一成员站", render(services=services).stderr)

    def test_promotion_credentials_and_isolation(self):
        services = {name: {"enabled": True, "image": "example:test"} for name in ("promotion", "catalog")}
        self.assertIn("base-audit-accounts", render(services=services).stderr)
        raw = {"services": {"base-audit-accounts": "accounts:10012"}}
        services["promotion"]["config"] = raw
        self.assertIn("shared-catalog", render(services={"promotion": services["promotion"]}).stderr)
        docs = objects(services=services)
        cfg = config(docs, "promotion")
        self.assertTrue(cfg["workflow"]["hostPort"])
        self.assertFalse(cfg["extra"]["enableSales"])
        self.assertEqual(cfg["services"]["base-audit-accounts"], "accounts:10012")
        self.assertEqual(cfg["extra"]["commerceTLS"]["serverNames"], {"shared-catalog": "shared-catalog"})
        self.assertNotEqual(cfg["extra"]["commerceTLS"]["keyFile"], cfg["extra"]["accountTLS"]["keyFile"])
        self.assertEqual(cfg["server"]["grpc"]["addr"], "0.0.0.0:10121")
        for target, client in (("catalog", "promotion"), ("promotion", "trade")):
            from_rule = docs["NetworkPolicy", "shared-" + target + "-commerce-ingress"]["spec"]["ingress"][-1]
            self.assertEqual(from_rule["from"], [{"podSelector": {"matchLabels": {INSTANCE: "shop", APP: "shared-" + client}}}])
        raw["extra"] = {"enableSales": True}
        self.assertTrue(config(objects(services=services), "promotion")["extra"]["enableSales"])
        raw["extra"] = {"accountTLS": {"keyFile": "FORBIDDEN"}}
        self.assertNotEqual(render(services=services).returncode, 0)
        self.assertNotIn("FORBIDDEN", render(services=services).stdout)

    def test_cart_requires_verified_accounts_and_separate_clients(self):
        services = {name: {"enabled": True, "image": "example:test"} for name in ("cart", "catalog")}
        denied = render(services=services)
        self.assertNotEqual(denied.returncode, 0)
        self.assertIn("base-audit-accounts", denied.stderr)
        raw = {"services": {"base-audit-accounts": "accounts:10012"}}
        services["cart"]["config"] = raw
        self.assertIn("shared-catalog", render(services={"cart": services["cart"]}).stderr)
        docs = objects(services=services)
        cfg = config(docs, "cart")
        self.assertTrue(cfg["workflow"]["hostPort"])
        self.assertTrue(cfg["workflow"]["namespace"])
        self.assertEqual(cfg["project"], "oipivot-sandbox")
        self.assertEqual(cfg["services"]["base-audit-accounts"], "accounts:10012")
        self.assertEqual(cfg["services"]["base-audit"], "base-audit.core.svc.cluster.example:10012")
        self.assertEqual(cfg["data"]["redis"], {"isSingle": True, "addr": "redis:6379", "db": 9})
        self.assertFalse(cfg["extra"]["disabledWrites"])
        for name, peer in (("catalog", "shared-catalog"), ("account", "base-audit")):
            self.assertEqual(cfg["extra"][name + "TLS"], {
                "certFile": f"/run/service-secret/{name}-client.crt",
                "keyFile": f"/run/service-secret/{name}-client.key",
                "caFile": f"/run/service-secret/{name}-ca.crt", "serverNames": {peer: peer},
            })
        self.assertIn("mtls", config(docs, "catalog")["server"]["grpc"])
        callers = docs["NetworkPolicy", "shared-catalog-commerce-ingress"]["spec"]["ingress"][-1]["from"]
        self.assertEqual(callers, [{"podSelector": {"matchLabels": {INSTANCE: "shop", APP: "shared-cart"}}}])
        self.assertNotIn(("Service", "shared-trade"), docs)
        self.assertNotIn("shared-trade", cfg["services"])
        self.assertEqual(cfg["server"]["grpc"], {
            "addr": "0.0.0.0:10120", "timeout": "10s",
            "mtls": {"certFile": "/run/service-secret/service.crt", "keyFile": "/run/service-secret/service.key",
                     "clientCAFile": "/run/service-secret/ca.crt"},
        })
        container, = docs["Deployment", "shared-cart"]["spec"]["template"]["spec"]["containers"]
        self.assertIn({"name": "OIPIVOT_REQUIRE_GRPC_MTLS", "value": "true"}, container["env"])
        for phase in ("startupProbe", "readinessProbe"):
            self.assertEqual(container[phase]["tcpSocket"]["port"], "grpc")
        ports = docs["Service", "shared-cart"]["spec"]["ports"]
        self.assertEqual({p["targetPort"]: p["port"] for p in ports}, {"grpc": 10120, "manage": 11120, "portal": 12120})
        ingress, internal = docs["NetworkPolicy", "shared-cart-commerce-ingress"]["spec"]["ingress"]
        self.assertEqual(ingress["from"], [{"namespaceSelector": {"matchLabels": {NS: "edge"}}}])
        self.assertEqual({p["port"] for p in ingress["ports"]}, {11120, 12120})
        self.assertEqual(internal, {
            "ports": [{"protocol": "TCP", "port": 10120}],
            "from": [{"podSelector": {"matchLabels": {INSTANCE: "shop", APP: "shared-trade"}}}],
        })
        for key, field in (("manageAuth", "tenantID"), ("extra", "accountTLS"), ("data", "secret"), ("server", "grpc")):
            services["cart"]["config"] = {**raw, key: {field: "TEST-DO-NOT-EMIT"}}
            failed = render(services=services)
            self.assertNotEqual(failed.returncode, 0)
            self.assertIn("Secret", failed.stderr)
            self.assertNotIn("TEST-DO-NOT-EMIT", failed.stdout + failed.stderr)
        raw["services"]["shared-catalog"] = "external:10116"
        raw["extra"] = {"disabledWrites": True}
        services["cart"]["config"] = raw
        external = config(objects(services={"cart": services["cart"]}), "cart")
        self.assertTrue(external["extra"]["disabledWrites"])
        self.assertEqual(external["services"]["shared-catalog"], "external:10116")

    def test_cart_with_commerce_opens_ingress_only(self):
        services = {name: {"enabled": True, "image": "example:test"} for name in (*SERVICES, "cart", "inventory")}
        services["cart"]["config"] = {"services": {"base-audit-accounts": "accounts:10012"}}
        docs = objects(services=services, commerce={"enabled": True})
        policy = docs["NetworkPolicy", "shared-cart-commerce-ingress"]["spec"]
        self.assertEqual(policy["ingress"][-1]["from"],
                         [{"podSelector": {"matchLabels": {INSTANCE: "shop", APP: "shared-trade"}}}])
        trade = config(docs, "trade")
        self.assertNotIn("shared-cart", trade["services"])
        self.assertNotIn("cartTLS", trade["extra"])

    def test_cart_routes_require_site_for_members(self):
        gateway = {"managed": True, "manageHost": "staff.test", "portalHost": "member.test"}
        services = {"catalog": {"enabled": True, "image": "example:test"}}

        def rules():
            data = objects(services=services, gateway=gateway)["ConfigMap", "shared-routes"]["data"]
            return {r["id"]: r["value"] for r in json.loads(data["apply.json"])["rules"] if r["enabled"]}

        self.assertEqual(set(rules()), {"shared-catalog-manage"})
        services["cart"] = {"enabled": True, "image": "example:test",
                            "config": {"services": {"base-audit-accounts": "accounts:10012"}}}
        self.assertEqual(set(rules()), {"shared-catalog-manage", "shared-cart-manage"})
        services["cart"]["memberSite"] = {"tenantID": "buyer", "realm": "default"}
        active = rules()
        for role, port in (("manage", 11120), ("portal", 12120)):
            rule = active[f"shared-cart-{role}"]
            self.assertEqual(rule["methods"], ["POST"])
            self.assertEqual(rule["uris"], [f"/api/shared/cart/{role}/plus/myCart/{op}" for op in ("change", "get")])
            self.assertEqual(rule["upstream"]["nodes"][0]["port"], port)
            self.assertEqual(rule["upstream"]["retries"], 0)
            headers = rule["plugins"]["proxy-rewrite"]["headers"]
            self.assertIn("X-Md-Global-Staff-Id", headers["remove"])
            self.assertEqual("X-Md-Global-Identity" in headers["remove"], role == "manage")
            self.assertEqual(headers.get("set"), None if role == "manage" else {
                "X-Md-Global-Tenantid": "buyer", "X-Md-Global-Realm": "default"})
        for host, tenant in (("*.test", "buyer"), ("member.test", "buyer:1")):
            gateway["portalHost"] = host
            services["cart"]["memberSite"]["tenantID"] = tenant
            self.assertIn("services.cart.memberSite", render(services=services, gateway=gateway).stderr)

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
        paths.update("/api/shared/fulfillment/manage/pickup/" + p for p in ("begin", "prepare", "preview", "rebatch", "redeem", "resolve"))
        paths.update("/api/shared/fulfillment/manage/return/" + p for p in ("arrival", "list", "visit"))
        self.assertEqual(set(rule["value"]["uris"]), paths)
        for name in ("nginx.conf.template", "site.local.conf"):
            nginx = (CHART.parents[1] / "docker/tenant-web" / name).read_text()
            rule, = [line.strip() for line in nginx.splitlines() if line.strip().startswith("location ~ ^/api/shared/fulfillment/")]
            self.assertEqual(rule, "location ~ ^/api/shared/fulfillment/manage/(?:work/(?:detail|list|shops|start|submit)|pickup/(?:begin|prepare|preview|rebatch|redeem|resolve)|return/(?:arrival|list|visit))$ {")
            block = nginx.split(rule)[1].split("proxy_pass")[0]
            self.assertIn("limit_except POST", block)
            self.assertIn("shared-fulfillment:11118;", block)

    def test_pickup_optional_inventory_client(self):
        services = {name: {"enabled": True, "image": "example:test"} for name in ("catalog", "fulfillment", "inventory")}
        off = config(objects(services=services), "fulfillment")
        self.assertNotIn("shared-inventory", off["services"])
        self.assertNotIn("inventoryTLS", off["extra"])
        settings = services["fulfillment"]["config"] = {"extra": {"pickupFulfillment": True}}
        docs = objects(services=services)
        on = config(docs, "fulfillment")
        self.assertEqual(on["services"]["shared-inventory"], "shared-inventory.sandbox-shared.svc.cluster.example:10119")
        self.assertEqual(on["extra"]["commerceTLS"], off["extra"]["commerceTLS"])
        self.assertIs(on["extra"]["pickupFulfillment"], True)
        self.assertEqual(on["extra"]["inventoryTLS"], {
            "certFile": "/run/service-secret/inventory-client.crt", "keyFile": "/run/service-secret/inventory-client.key",
            "caFile": "/run/service-secret/inventory-ca.crt", "serverNames": {"shared-inventory": "shared-inventory"},
        })
        del services["inventory"]
        self.assertIn("shared-inventory", render(services=services).stderr)
        settings["services"] = {"shared-inventory": "private-stock:10119"}
        self.assertEqual(config(objects(services=services), "fulfillment")["services"]["shared-inventory"], "private-stock:10119")
        settings["extra"]["inventoryTLS"] = {"keyFile": "raw.key"}
        self.assertIn("inventoryTLS", render(services=services).stderr)
        settings["extra"] = {"pickupFulfillment": "true"}
        self.assertIn("pickupFulfillment", render(services=services).stderr)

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

    def test_finance_reader_secret_does_not_enter_config_map(self):
        result = render(services={
            "catalog": {"enabled": True, "image": "example:test"},
            "fulfillment": {"enabled": True, "image": "example:test",
                            "config": {"extra": {"financeReader": {"tenants": ["seller"]}}}},
        })
        self.assertNotEqual(0, result.returncode)
        self.assertIn("financeReader", result.stderr)

    def test_manual_grpc_grants_only_add_one_peer_and_port(self):
        examples = CHART.parent / "examples"
        for target, filename, namespace, release, caller in (
            ("payment", "payment-owner-ingress.yaml", "dev-business", "sales", "business-sales"),
            ("fulfillment", "fulfillment-external-trade-ingress.yaml", "dev-shared", "checkout", "shared-trade"),
            ("fulfillment", "fulfillment-finance-ingress.yaml", "dev-shared", "books", "shared-finance"),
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
