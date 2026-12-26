"""检查基础服务目录、依赖图和每个环境的路由归属。运行需要 Helm 和 PyYAML。"""
import json
import re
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
    def test_commerce_ingress_matches_shared_dependencies(self):
        shared = yaml.safe_load((CHART.parent / "shared/catalog.yaml").read_text())
        expected = {}
        for service in ("catalog", "cart", "promotion", "aftersale", "invoice", "finance", "trade", "fulfillment", "inventory"):
            for dep, port in shared[service]["dependencies"].items():
                if not dep.startswith("shared-"):
                    expected.setdefault((dep, port), set()).add("shared-" + service)
        self.assertNotIn(("platform-base-iam", 10006), expected)
        self.assertEqual(expected["base-payment", 10023], {"shared-trade", "shared-finance"})
        # 商品图片、库存凭证分别按工作负载放行，沿用存储专用策略。
        self.assertEqual(expected.pop(("base-static", 10004)), {"shared-catalog", "shared-inventory", "shared-invoice", "shared-finance"})
        storage_clients = {"shared-" + name for name, spec in shared.items()
                           if "base-static" in spec.get("dependencies", {})}
        prior = {"from": [{"podSelector": {"matchLabels": {"app": "other"}}}], "ports": [{"port": 10012}]}
        values = {
            "gateway": {"managed": False}, "sharedNamespace": "shop",
            "commerce": None,  # 旧 release 复用 values 时缺少新增配置块。
            "shared": {"mysql": "mysql:3306", "redis": "redis:6379", "auditProject": "example",
                       "objectStore": {"endpoint": "https://s3.example.invalid", "region": "test", "bucket": "test-base"}},
            "platformIAM": {"enabled": True},
            "services": {key: {"enabled": True} for key in
                         ("audit", "subscription", "iam", "tenant", "safe", "user", "artifact", "static", "payment")},
        }
        values["services"]["audit"]["extraIngress"] = [prior]
        values["services"]["subscription"]["config"] = {"tenantValidity": {"allowedIssuers": ["shared-trade"]}}
        for switch in (None, "commerce", "subscriptionPurchase"):
            with self.subTest(switch=switch):
                result = render("test-base", {**values, **({switch: {"enabled": True}} if switch else {})})
                self.assertEqual(result.returncode, 0, result.stderr)
                policies = {x["metadata"]["name"]: x["spec"]["ingress"] for x in yaml.safe_load_all(result.stdout)
                            if x and x["kind"] == "NetworkPolicy"}
                self.assertIn(prior, policies["base-audit"])
                actual = {}
                for name, rules in policies.items():
                    for rule in rules:
                        if not any("namespaceSelector" in peer for peer in rule["from"]):
                            continue
                        origin, = rule["from"]
                        namespace = origin["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"]
                        if namespace == "gateway":
                            continue
                        self.assertEqual(namespace, "shop")
                        expression, = origin["podSelector"]["matchExpressions"]
                        self.assertEqual((expression["key"], expression["operator"]), ("app.kubernetes.io/name", "In"))
                        port, = rule["ports"]
                        self.assertEqual(port["protocol"], "TCP")
                        self.assertNotIn((name, port["port"]), actual)
                        actual[name, port["port"]] = set(expression["values"])
                self.assertEqual(actual.pop(("base-static", 10004)), storage_clients)
                self.assertEqual(actual.pop(("base-subscription", 10011)), {"shared-trade"})
                if switch == "subscriptionPurchase":
                    self.assertEqual(actual.pop(("base-subscription", 13011)),
                                     {"shared-catalog", "shared-trade", "shared-fulfillment"})
                self.assertEqual(actual, expected if switch else {})

    def test_purchase_port_scope(self):
        values = {
            "services": {"subscription": {"enabled": True}},
            "shared": {"mysql": "mysql:3306", "services": {"base-audit": "base-audit:10012", "base-tenant": "base-tenant:10017"}},
            "gateway": {"managed": False}, "sharedNamespace": "dev-commerce",
        }
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("13011", result.stdout)
        shop = {"realm": "default", "sellerTenantID": "10000", "shopID": "shop001"}
        values["subscriptionPurchase"] = {"enabled": True, "shops": [shop]}
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = {doc["kind"]: doc for doc in yaml.safe_load_all(result.stdout) if doc}
        cfg = yaml.safe_load(docs["ConfigMap"]["data"]["config.yaml"])
        self.assertEqual(cfg["extra"]["commerce"]["shops"], [shop])
        self.assertEqual(cfg["extra"]["commerce"]["mtls"]["clientCAFile"], "/run/base-secret/commerce-ca.crt")
        self.assertIn({"name": "commerce", "port": 13011, "targetPort": "commerce"}, docs["Service"]["spec"]["ports"])
        container = docs["Deployment"]["spec"]["template"]["spec"]["containers"][0]
        self.assertIn({"name": "commerce", "containerPort": 13011}, container["ports"])
        ingress = docs["NetworkPolicy"]["spec"]["ingress"]
        rule, = [row for row in ingress if not row.get("ports") or any(p["port"] == 13011 for p in row["ports"])]
        origin, = rule["from"]
        self.assertEqual(origin["namespaceSelector"]["matchLabels"], {"kubernetes.io/metadata.name": "dev-commerce"})
        self.assertEqual(set(origin["podSelector"]["matchExpressions"][0]["values"]),
                         {"shared-catalog", "shared-fulfillment", "shared-trade"})
        for ports in ([], [{"port": "commerce"}], [{"port": 13010, "endPort": 13012}], [{}]):
            values["services"]["subscription"]["extraIngress"] = [{"ports": ports}]
            self.assertNotEqual(render("dev-base", values).returncode, 0)
        del values["services"]["subscription"]["extraIngress"]
        values["subscriptionPurchase"]["enabled"] = "false"
        self.assertNotEqual(render("dev-base", values).returncode, 0)
        values["subscriptionPurchase"]["enabled"] = True
        values["services"]["subscription"]["enabled"] = False
        self.assertNotEqual(render("dev-base", values).returncode, 0)

    def test_graph_and_routes(self):
        work_disks = {
            "analysis": ("256Mi", "5Gi", "4Gi"), "artifact": ("2Gi", "26Gi", "24Gi"),
            "device": ("512Mi", "9Gi", "8Gi"), "static": ("512Mi", "9Gi", "8Gi"),
            "knowledge": ("128Mi", "3Gi", "2Gi"),
        }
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
                    app = pod["containers"][0]
                    request, limit, tmp = work_disks.get(key, ("64Mi", "1Gi", None))
                    self.assertEqual(app["resources"], {
                        "requests": {"cpu": "25m", "memory": "64Mi", "ephemeral-storage": request},
                        "limits": {"ephemeral-storage": limit},
                    })
                    volumes = {v["name"]: v["emptyDir"] for v in pod["volumes"] if "emptyDir" in v}
                    mounts = [m["name"] for m in app["volumeMounts"] if m["mountPath"] == "/tmp"]
                    self.assertEqual(volumes, {"work-tmp": {"sizeLimit": tmp}} if tmp else {})
                    self.assertEqual(mounts, list(volumes))
                    self.assertEqual(pod["initContainers"][0]["resources"], {"requests": {"cpu": "5m", "memory": "8Mi"}})
                    endpoints = pod["initContainers"][0]["args"][2:]
                    for dep in CATALOG[key]["requires"]:
                        target = "platform-base-iam" if dep == "platform-iam" else "base-" + dep
                        port = 14010 if (key, dep) == ("knowledge", "workflow") else CATALOG[dep]["ports"]["grpc"]
                        self.assertIn(f"{target}:{port}", endpoints)
                cfg = yaml.safe_load(next(o["data"]["config.yaml"] for o in docs if o["metadata"]["name"] == "base-user-config"))
                self.assertEqual(cfg["data"]["redis"]["db"], {"dev-base": 0, "test-base": 5, "poc-base": 10}[namespace])
                self.assertEqual(cfg["data"]["cache"]["prefix"], namespace + ":base-user:")
                rules = next(o["data"] for o in docs if o["metadata"]["name"] == "base-routes")
                active = [r for r in json.loads(rules["apply.json"])["rules"] if r["enabled"]]
                self.assertEqual({r["id"] for r in active}, {
                    f"base-{name}-manage" for name in names - {"payment"} if "manage" in CATALOG[name]["ports"]
                })
                for rule in active:
                    params = rule["parameters"]
                    self.assertIn(params["port"], [p["port"] for p in services[params["service"]] if p["name"] == "manage"])
                    self.assertEqual(params["hosts"], values["gateway"]["manageHosts"])
                self.assertTrue(all(not r["enabled"] for r in json.loads(rules["remove.json"])["rules"]))

    def test_resource_request_overrides(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["resources"] = {"requests": {"memory": "96Mi"}, "limits": {"cpu": "1", "memory": "256Mi", "ephemeral-storage": "2Gi"}}
        values["services"]["audit"]["resources"] = {"requests": {"cpu": "50m"}, "limits": {"memory": "512Mi", "ephemeral-storage": "3Gi"}}
        values["services"]["artifact"].update(tmpSizeLimit="32Gi", resources={"limits": {"ephemeral-storage": "34Gi"}})
        values["platformIAM"]["resources"] = {"requests": {"memory": "128Mi"}, "limits": {"cpu": "2"}}
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        pods = {doc["metadata"]["name"]: doc["spec"]["template"]["spec"]
                for doc in yaml.safe_load_all(result.stdout) if doc and doc["kind"] == "Deployment"}
        for name, cpu, memory, storage in (("base-audit", "50m", "96Mi", "3Gi"),
                                           ("platform-base-iam", "25m", "128Mi", "2Gi"),
                                           ("base-iam", "25m", "96Mi", "2Gi")):
            self.assertEqual(pods[name]["containers"][0]["resources"], {
                "requests": {"cpu": cpu, "memory": memory, "ephemeral-storage": "64Mi"},
                "limits": {"ephemeral-storage": storage},
            })
        artifact = pods["base-artifact"]
        self.assertEqual(artifact["containers"][0]["resources"]["limits"], {"ephemeral-storage": "34Gi"})
        self.assertIn({"name": "work-tmp", "emptyDir": {"sizeLimit": "32Gi"}}, artifact["volumes"])
        values["services"]["artifact"]["secretMounts"] = {"work-tmp": "example"}
        conflict = render("dev-base", values)
        self.assertNotEqual(conflict.returncode, 0)
        self.assertIn("secretMounts.work-tmp", conflict.stderr)

    def test_platform_site_routes_match_consumers(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["gateway"]["platformSiteHosts"] = ["console.dev.example.com"]
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        data = next(doc["data"] for doc in yaml.safe_load_all(result.stdout)
                    if doc and doc["metadata"]["name"] == "base-routes")
        rules = [r for r in json.loads(data["apply.json"])["rules"] if r["id"].startswith("site-") and r["enabled"]]
        self.assertTrue(all(len(r["id"]) <= 32 for r in rules))
        matches = {}
        for rule in rules:
            route = rule["value"]
            self.assertEqual(route["hosts"], ["console.dev.example.com"])
            for uri in route["uris"]:
                key = (route["methods"][0], uri)
                self.assertNotIn(key, matches)
                matches[key] = route
        nginx = (ROOT / "deploy/docker/base/nginx.conf").read_text()
        expected = set(re.findall(r'"(GET|POST|DELETE|PUT):(/api/[^"]+/manage/[^"]+)" ', nginx))
        # 特约商户动作仅通过支付的专用路由发布，平台站点清单不得重复登记。
        payment = yaml.safe_load((CHART / "payment-http.yaml").read_text())["payment"]
        partner = {("POST", "/api/base/payment/manage/" + path)
                   for path in payment["manage"]["paths"] if path.startswith("partner/") or path == "merchant/use/review"}
        self.assertEqual(len(partner), 4)
        self.assertFalse(partner.intersection(matches))
        self.assertEqual(expected, {key for key in matches if "/manage/" in key[1]} | partner)
        for method, action in [("GET", "settings"), ("POST", "edit")]:
            site = matches[method, "/api/base/tenant/manage/site/" + action]
            self.assertEqual(site["upstream"]["nodes"][0]["host"], "base-tenant.dev-base.svc.cluster.local")
        for prefix, service in [("/api/platform/base/iam", "platform-base-iam"), ("/api/base/iam", "base-iam")]:
            for role, method, suffix in [("portal", "POST", "id/create"), ("manage", "GET", "role/detail")]:
                route = matches[method, f"{prefix}/{role}/{suffix}"]
                self.assertEqual(route["upstream"]["nodes"][0]["host"], service + ".dev-base.svc.cluster.local")
                rewrite = route["plugins"]["proxy-rewrite"]
                self.assertEqual("regex_uri" in rewrite, service == "platform-base-iam")
        self.assertNotIn(("GET", "/api/platform/base/iam/portal/id/create"), matches)
        self.assertNotIn(("GET", "/api/platform/base/iam/portal/health"), matches)
        subscription = "/api/base/subscription/manage/"
        self.assertIn(("GET", subscription + "plan/detail"), matches)
        for action in ("plan/list", "plan/setSellable", "plan/applicable", "term/list", "term/batchGet", "term/detail",
                       "term/changes", "term/changeDetail", "term/resourcePacks", "term/resourcePackDetail"):
            self.assertIn(("POST", subscription + action), matches)
            self.assertNotIn(("GET", subscription + action), matches)
        for method, path in matches:
            if path.startswith(subscription):
                self.assertNotRegex(path, r"/(quota|usageRecord)/|/(open|cancel)$")
        values["gateway"]["manageHosts"] = values["gateway"]["platformSiteHosts"]
        self.assertNotEqual(render("dev-base", values).returncode, 0)

    def test_tenant_site_matches_portal_contract(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        host = "tenant.dev.example.com"
        values["gateway"]["tenantSiteHosts"] = [host]
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        data = next(doc["data"] for doc in yaml.safe_load_all(result.stdout)
                    if doc and doc["metadata"]["name"] == "base-routes")
        rules = [r for r in json.loads(data["apply.json"])["rules"] if r["id"].startswith("tenant-")]
        remove = {r["id"] for r in json.loads(data["remove.json"])["rules"] if not r["enabled"]}
        nginx = (ROOT / "deploy/docker/tenant-web/nginx.conf.template").read_text()
        locations = re.findall(r"location ([~=]) (\S+) \{", nginx)
        for file in (CHART / "tenant-http").glob("*.yaml"):
            service = file.stem
            prefix = f"/api/base/{service}/portal/"
            matched = set()
            for rule in rules:
                if not rule["id"].startswith(f"tenant-{service}-"):
                    continue
                route = rule["value"]
                self.assertEqual(rule["resource"], "routes")
                self.assertLessEqual(len(rule["id"]), 32)
                lua = route["plugins"]["serverless-pre-function"]["functions"][0]
                self.assertEqual(set(re.findall(r'app ~= "([^"]+)"', lua)), {"workspace-app", "personal", "console"})
                self.assertIn('then app = "workspace" end', lua)
                self.assertIn('set_header("X-Md-Global-App", app)', lua)
                if service in {"iam", "user"}:
                    self.assertIn("Set-Cookie", route["plugins"]["response-rewrite"]["headers"]["remove"])
                self.assertIn(rule["id"], remove)
                self.assertEqual(route["hosts"], [host])
                node = route["upstream"]["nodes"][0]
                self.assertEqual(node["host"], f"base-{service}.dev-base.svc.cluster.local")
                self.assertEqual(node["port"], CATALOG[service]["ports"]["portal"])
                for uri in route["uris"]:
                    pair = (route["methods"][0], uri)
                    self.assertNotIn(pair, matched)
                    matched.add(pair)
            bindings = set()
            for proto in (ROOT / "backend/api/base" / service).rglob("*.proto"):
                bindings.update(re.findall(r'(get|post|put|delete|patch)\s*:\s*"([^"]+)"', proto.read_text()))
            expected = {(verb.upper(), path) for verb, path in bindings if path.startswith(prefix) and
                        any(re.fullmatch(expr, path) if op == "~" else expr == path for op, expr in locations)}
            if service == "crdt":
                self.assertIn('const portalWS = "/api/base/crdt/portal/ws"',
                              (ROOT / "backend/base/crdt/internal/server/server.go").read_text())
                expected.add(("GET", prefix + "ws"))
                self.assertTrue(next(r["value"] for r in rules if r["id"] == "tenant-crdt-websocket-get")["enable_websocket"])
            self.assertEqual(matched, expected)
            if service == "knowledge":
                limited = set()
                for op, pattern, body in re.findall(r"location ([~=]) (\S+) \{(.*?)\n    \}", nginx, re.S):
                    if "client_max_body_size 4m;" in body:
                        limited.update(path for _, path in matched if
                                       (re.fullmatch(pattern, path) if op == "~" else pattern == path))
                self.assertEqual(limited, {prefix + "doc/saveDraft", prefix + "package/import"})
            if service == "subscription":
                self.assertEqual(matched, {
                    ("POST", prefix + "budget/list"), ("POST", prefix + "budget/set"),
                    ("POST", prefix + "credits/balance"),
                    ("GET", prefix + "term/current"), ("POST", prefix + "term/resourcePacks"),
                    ("GET", prefix + "subscription/detail"), ("POST", prefix + "subscription/list"),
                })
                site = (ROOT / "deploy/docker/tenant-web/site.local.conf").read_text()
                # 统一站与独立站的订阅入口一致，内部签发、平台写入和旧用量接口均不对员工开放。
                for gateway in (nginx, site):
                    patterns = re.findall(r"location ~ (\S*base/subscription/\S+) \{", gateway)
                    for _, path in matched:
                        self.assertTrue(any(re.fullmatch(pattern, path) for pattern in patterns), path)
                    for path in ("portal/quota/list", "portal/usageRecord/list", "portal/term/issue",
                                 "portal/term/apply", "manage/term/apply", "manage/term/resourcePacks",
                                 "manage/term/detail", "manage/term/changeDetail", "manage/term/resourcePackDetail"):
                        self.assertFalse(any(re.fullmatch(pattern, "/api/base/subscription/" + path)
                                             for pattern in patterns), path)
        values["gateway"]["platformSiteHosts"] = [host]
        self.assertNotEqual(render("dev-base", values).returncode, 0)

    def test_subscription_menu_actions(self):
        docker = ROOT / "deploy/docker"
        rbac = yaml.safe_load((docker / "base/platform-menu.yaml").read_text())["extra"]["syncRBAC"]
        actions = {op["name"] for op in rbac["operations"]["data"]}
        self.assertIn("/api.base.tenant.BaseTenantManage/AllRealm", actions)
        for method in ("GetCreditBalance", "ReconcileCredits", "ReverseCredits"):
            self.assertIn("/api.base.subscription.BaseSubscriptionManagePlus/" + method, actions)
        self.assertIn("/api.base.subscription.BaseSubscriptionManage/DetailPlan", actions)
        for method in ("ListApplicablePlans", "ListResourcePacks", "DetailResourcePack", "BatchGetTerms",
                       "ListTerms", "DetailTerm", "ListTermChanges", "DetailTermChange", "GiftTerm", "GrantTerm", "SetPlanSellable"):
            self.assertIn("/api.base.subscription.BaseSubscriptionManagePlus/" + method, actions)
        self.assertFalse(any(re.search(r"Quota|UsageRecord|/(Open|Cancel)$", action)
                             for action in actions if action.startswith("/api.base.subscription.")))
        menus = {menu["name"] for menu in rbac["policies"]["data"] if menu["service"] == "base-subscription"}
        self.assertTrue(menus.isdisjoint({"platform-subscription-quota", "platform-subscription-usageRecord"}))
        for host, menu in (("tenant-web", "base-subscription-overview"), ("tenant-app", "mobile-subscription")):
            sql = (docker / host / "menus.sql").read_text()
            portals = {"Plus/CurrentTerm", "Plus/ListResourcePacks"}
            if host == "tenant-web":
                portals.update({"/DetailSubscription", "/ListSubscription"})
            found = re.findall(r"\('([^']+)', '([^']+)', '/api\.base\.subscription\.BaseSubscriptionPortal([^']+)'", sql)
            expected = {(menu, "read", suffix) for suffix in portals}
            if host == "tenant-web":
                expected.add(("shared-ai-models", "read", "Plus/MyCreditBalance"))
                expected.add(("base-subscription-budgets", "read", "Plus/ListBudgets"))
                expected.add(("base-subscription-budgets", "write", "Plus/SetBudget"))
            self.assertEqual(set(found), expected)

    def test_eval_isolated_listener_and_worker(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["sharedNamespace"] = "dev-executors"
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(result.stdout) if o}
        config = yaml.safe_load(docs["ConfigMap", "base-eval-config"]["data"]["config.yaml"])
        self.assertEqual(config["manageAuth"]["addr"], "platform-base-iam:10006")
        self.assertEqual(config["portalAuth"]["addr"], "base-iam:10006")
        self.assertEqual(config["workflow"]["namespace"], "dev-base")
        self.assertTrue(config["workflow"]["hostPort"])
        self.assertEqual(config["server"]["grpc"]["mtls"], {
            "certFile": "/run/base-secret/eval.crt",
            "keyFile": "/run/base-secret/eval.key",
            "clientCAFile": "/run/base-secret/eval-ca.crt",
        })
        self.assertEqual(config["extra"]["keyFile"], "/run/base-secret/eval-fields.json")
        self.assertEqual(config["extra"]["auditProducer"]["unscopedTenant"], "1000")
        sub = yaml.safe_load(docs["ConfigMap", "base-subscription-config"]["data"]["config.yaml"])
        self.assertIn("base-eval", sub["tenantValidity"]["allowedIssuers"])
        ports = docs["Service", "base-eval"]["spec"]["ports"]
        self.assertEqual({p["name"]: p["port"] for p in ports}, {"grpc": 10022, "manage": 11022, "portal": 12022})
        rules = docs["NetworkPolicy", "base-eval"]["spec"]["ingress"]
        allowed, = [r for r in rules if not r.get("ports") or any(p["port"] == 10022 for p in r["ports"])]
        source, = allowed["from"]
        self.assertEqual(source["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"], "dev-executors")
        self.assertEqual(source["podSelector"]["matchExpressions"][0]["values"], ["shared-ai"])
        values["services"]["eval"]["extraIngress"] = [{"ports": [{"port": 10022}]}]
        self.assertIn("eval.extraIngress", render("dev-base", values).stderr)
        values["services"]["eval"] = {"enabled": False}
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("name: base-eval-config", result.stdout)

    def test_model_exclusive_listeners(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())

        def manifests():
            result = render("dev-base", values)
            self.assertEqual(result.returncode, 0, result.stderr)
            return {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(result.stdout) if o}

        docs = manifests()
        cfg = yaml.safe_load(docs["ConfigMap", "base-model-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["services"]["base-subscription-credits"], "base-subscription:15011")
        self.assertEqual(cfg["server"]["grpc"]["mtls"]["clientCAFile"], "/run/base-secret/model-ca.crt")
        tls = cfg["extra"]["creditsTLS"]
        self.assertEqual(tls["serverName"], "base-subscription")
        self.assertEqual(tls["keyFile"], "/run/base-secret/credits.key")
        self.assertEqual(cfg["manageAuth"]["addr"], "platform-base-iam:10006")
        self.assertEqual(cfg["portalAuth"]["addr"], "base-iam:10006")
        cfg = yaml.safe_load(docs["ConfigMap", "base-subscription-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["extra"]["credits"]["addr"], "0.0.0.0:15011")
        self.assertEqual(cfg["extra"]["credits"]["mtls"]["clientCAFile"], tls["caFile"])
        ports = docs["Service", "base-subscription"]["spec"]["ports"]
        self.assertIn({"name": "credits", "port": 15011, "targetPort": "credits"}, ports)
        for service, port, client in [("base-model", 10021, "shared-ai"), ("base-subscription", 15011, "base-model")]:
            rules = docs["NetworkPolicy", service]["spec"]["ingress"]
            allowed, = [r for r in rules if not r.get("ports") or any(p["port"] == port for p in r["ports"])]
            source, = allowed["from"]
            if service == "base-model":
                self.assertEqual(source["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"], "dev-shared")
                self.assertEqual(source["podSelector"]["matchExpressions"][0]["values"], [client])
            else:
                self.assertEqual(source, {"podSelector": {"matchLabels": {
                    "app.kubernetes.io/name": client, "app.kubernetes.io/instance": "base"}}})
        for ports in ([], [{"port": "credits"}], [{"port": 14999, "endPort": 15011}]):
            values["services"]["subscription"]["extraIngress"] = [{"ports": ports}]
            self.assertIn("subscription.extraIngress", render("dev-base", values).stderr)
        values["services"]["subscription"].pop("extraIngress")
        values["services"]["model"]["enabled"] = False
        docs = manifests()
        self.assertNotIn(("Service", "base-model"), docs)
        self.assertNotIn("15011", str(docs["Service", "base-subscription"]))
        self.assertNotIn("credits:", docs["ConfigMap", "base-subscription-config"]["data"]["config.yaml"])

    def test_knowledge_listener_and_gateway_contract(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = {(o["kind"],o["metadata"]["name"]): o for o in yaml.safe_load_all(result.stdout) if o}
        def config(name):
            return yaml.safe_load(docs["ConfigMap", name+"-config"]["data"]["config.yaml"])
        knowledge = config("base-knowledge")
        self.assertEqual(knowledge["services"]["base-workflow"], "base-workflow:14010")
        self.assertEqual(knowledge["services"]["shared-studio"], "shared-studio.dev-shared.svc.cluster.local:10208")
        self.assertIn("mtls", knowledge["server"]["grpc"])
        self.assertEqual(knowledge["extra"]["runtimeTLS"]["serverNames"]["base-workflow"], "base-workflow")
        workflow = config("base-workflow")
        self.assertNotIn("runtimeCallers", workflow["extra"])
        self.assertEqual(workflow["extra"]["knowledgeGRPC"]["addr"], "0.0.0.0:14010")
        self.assertIn(14010, [p["port"] for p in docs["Service","base-workflow"]["spec"]["ports"]])
        rules = docs["NetworkPolicy","base-workflow"]["spec"]["ingress"]
        knowledge_rule, = [r for r in rules if any(p["port"]==14010 for p in r.get("ports",[]))]
        self.assertEqual(knowledge_rule["from"][0]["podSelector"]["matchLabels"]["app.kubernetes.io/name"],"base-knowledge")
        api = ROOT / "backend/api/base/knowledge/v1"
        for surface, filename, methods in [
            ("portal", "plus_portal_service.proto", yaml.safe_load((CHART/"tenant-http/knowledge.yaml").read_text())["scoped"]),
            ("manage", "plus_service.proto", yaml.safe_load((CHART/"platform-http.yaml").read_text())["knowledge"]["manage"])]:
            routes = re.findall(r'post:\s*"/api/base/knowledge/'+surface+r'/([^"]+)"', (api/filename).read_text())
            self.assertCountEqual(routes, methods["POST"])
            self.assertNotIn("FetchSource", str(methods))
            docker = ROOT / "deploy/docker"
            if surface == "manage":
                proxy = (docker / "base/nginx.conf").read_text()
                paths = re.findall(r'"POST:/api/base/knowledge/manage/([^"]+)" base-knowledge:11013;', proxy)
            else:
                proxy = (docker / "tenant-web/nginx.conf.template").read_text()
                paths = []
                # 逐项展开精确路径及有限枚举，拒绝宽泛匹配、重复映射或未登记的操作。
                for op, pattern, body in re.findall(r"location (\S+) (\S*?/api/base/knowledge/portal/\S+) \{(.*?)\n    \}", proxy, re.S):
                    self.assertIn("if ($request_method != POST) { return 404; }", body)
                    self.assertIn("set $service base-knowledge:12013;", body)
                    if op == "=":
                        choices = [pattern.removeprefix("/api/base/knowledge/portal/")]
                    else:
                        self.assertEqual(op, "~")
                        self.assertTrue(pattern.startswith("^/api/base/knowledge/portal/") and pattern.endswith("$"))
                        expr = pattern.removeprefix("^/api/base/knowledge/portal/").removesuffix("$")
                        stem, marker, options = expr.partition("(?:")
                        choices = [expr]
                        if marker:
                            self.assertTrue(options.endswith(")"))
                            choices = [stem + name for name in options[:-1].split("|")]
                    for path in choices:
                        self.assertRegex(path, r"^[A-Za-z]+/[A-Za-z]+$")
                        paths.append(path)
            self.assertCountEqual(routes, paths)

    def test_knowledge_workflow_endpoint_is_the_wait_target(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["services"]["workflow"]["enabled"] = False
        result = render("dev-base", values)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("shared.services.base-workflow", result.stderr)
        for shared, override in (("wf-ext:14010", ""), ("", "wf-private:16010"),
                                 ("wf-ext:14010", "wf-private:16010")):
            with self.subTest(shared=shared, override=override):
                values["shared"]["services"] = {"base-workflow": shared} if shared else {}
                cfg = values["services"]["knowledge"]["config"]
                cfg["services"] = {"base-workflow": override} if override else {}
                result = render("dev-base", values)
                self.assertEqual(result.returncode, 0, result.stderr)
                docs = {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(result.stdout) if o}
                endpoint = override or shared
                service = yaml.safe_load(docs["ConfigMap", "base-knowledge-config"]["data"]["config.yaml"])
                self.assertEqual(service["services"]["base-workflow"], endpoint)
                pod = docs["Deployment", "base-knowledge"]["spec"]["template"]["spec"]
                targets = pod["initContainers"][0]["args"][2:]
                self.assertIn(endpoint, targets)
                self.assertNotIn("base-workflow:14010", targets)
                if override and shared:
                    self.assertNotIn(shared, targets)

    def test_analysis_and_studio_are_optional_runtime_peers(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        services = values["services"]
        for enabled, peers, expected in (
            (False, {"shared-studio": ""}, ""),
            (False, {"base-analysis": "analysis.remote:15015"}, "analysis.remote:15015"),
            (True, {}, "base-analysis:10015"),
            (True, {"base-analysis": ""}, ""),
        ):
            with self.subTest(enabled=enabled, peers=peers):
                services["analysis"]["enabled"] = enabled
                services["knowledge"]["config"]["services"] = peers
                result = render("dev-base", values)
                self.assertEqual(result.returncode, 0, result.stderr)
                docs = {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(result.stdout) if o}
                cfg = yaml.safe_load(docs["ConfigMap", "base-knowledge-config"]["data"]["config.yaml"])
                self.assertEqual(cfg["services"]["base-analysis"], expected)
                studio = peers.get("shared-studio", "shared-studio.dev-shared.svc.cluster.local:10208")
                self.assertEqual(cfg["services"]["shared-studio"], studio)
                pod = docs["Deployment", "base-knowledge"]["spec"]["template"]["spec"]
                targets = pod["initContainers"][0]["args"][2:]
                self.assertFalse({"base-analysis:10015", expected, studio, ""}.intersection(targets))

    def test_knowledge_uses_static_without_storage_credentials(self):
        image_config = yaml.safe_load((ROOT / "backend/base/knowledge/configs/config.yaml").read_text())
        self.assertIs(image_config["data"]["noCreateSchema"], False)
        self.assertEqual(image_config["services"]["base-static"], "base-static:10004")
        compose = yaml.safe_load((ROOT / "deploy/docker/base/compose.yaml").read_text())["services"]["base-knowledge"]
        self.assertIn("base-static", compose["depends_on"])
        self.assertFalse(any("object-store" in path for path in compose["volumes"]))
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["services"]["knowledge"]["config"]["data"] = {"noCreateSchema": True}
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(result.stdout) if o}
        config = yaml.safe_load(docs["ConfigMap", "base-knowledge-config"]["data"]["config.yaml"])
        self.assertIs(config["data"]["noCreateSchema"], True)
        self.assertNotIn("objectStore", config["data"])
        pod = docs["Deployment", "base-knowledge"]["spec"]["template"]["spec"]
        targets = pod["initContainers"][0]["args"][2:]
        self.assertIn("base-static:10004", targets)
        self.assertNotIn("s3.example.internal:443", targets)

    def test_knowledge_clients_match_direct_dependencies(self):
        shared = yaml.safe_load((CHART.parent / "shared/catalog.yaml").read_text())
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["sharedNamespace"] = "apps"
        values["services"]["im"]["enabled"] = False
        knowledge = values["services"]["knowledge"]
        self.assertCountEqual(knowledge.get("sharedClients", []), ["shared-ai", "shared-studio"])
        for selected in (["shared-ai", "shared-studio"], ["shared-ai"], ["shared-studio"], []):
            with self.subTest(selected=selected):
                knowledge["sharedClients"] = selected
                result = render("dev-base", values)
                self.assertEqual(result.returncode, 0, result.stderr)
                # 所有配置了 Static 直连的服务均需要独立访问，知识库调用方只追加自身的其他依赖。
                storage_clients = {"shared-" + name for name, spec in shared.items()
                                   if "base-static" in spec.get("dependencies", {})}
                expected, actual = {
                    ("base-static", 10004): storage_clients,
                    ("base-model", 10021): {"shared-ai"},
                    ("base-eval", 10022): {"shared-ai"},
                }, {}
                for source in selected:
                    for target, port in shared[source.removeprefix("shared-")]["dependencies"].items():
                        if not target.startswith("shared-"):
                            expected.setdefault((target, port), set()).add(source)
                for doc in yaml.safe_load_all(result.stdout):
                    if not doc or doc["kind"] != "NetworkPolicy" or doc["metadata"]["name"] == "base-subscription":
                        continue
                    for rule in doc["spec"]["ingress"]:
                        if not any("namespaceSelector" in peer for peer in rule["from"]):
                            continue
                        origin, = rule["from"]
                        namespace = origin["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"]
                        if namespace == "gateway":
                            continue
                        self.assertEqual(namespace, "apps")
                        expr, = origin["podSelector"]["matchExpressions"]
                        self.assertEqual((expr["key"], expr["operator"]), ("app.kubernetes.io/name", "In"))
                        port, = rule["ports"]
                        self.assertEqual(port["protocol"], "TCP")
                        key = (doc["metadata"]["name"], port["port"])
                        self.assertNotIn(key, actual)
                        actual[key] = set(expr["values"])
                self.assertEqual(actual, expected)
        for invalid in ("shared-ai", ["shared-unknown"]):
            knowledge["sharedClients"] = invalid
            result = render("dev-base", values)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("sharedClients", result.stderr)

    def test_missing_dependency_is_named(self):
        result = render("dev-base", {"services": {"knowledge": {"enabled": True}}})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("shared.services.base-audit", result.stderr)

    def test_subscription_requires_tenant_without_signing(self):
        # 常规套餐管理也要查询单位。不能把地址留在可选的凭证签发覆盖配置里。
        configs = ROOT / "backend/base/subscription/configs"
        for filename in ("config.yaml", "examples/zz-deployment.yaml.example"):
            cfg = yaml.safe_load((configs / filename).read_text())
            self.assertEqual(cfg["services"]["base-tenant"], f"base-tenant:{CATALOG['tenant']['ports']['grpc']}")
        compose = yaml.safe_load((ROOT / "deploy/docker/base/compose.yaml").read_text())
        self.assertIn("base-tenant", compose["services"]["base-subscription"]["depends_on"])
        values = {"services": {"subscription": {"enabled": True}}, "shared": {
            "mysql": "mysql:3306", "services": {"base-audit": "audit.external:10012"},
        }}
        missing = render("dev-base", values)
        self.assertNotEqual(missing.returncode, 0)
        self.assertIn("shared.services.base-tenant", missing.stderr)
        external = "tenant.external:10017"
        values["shared"]["services"]["base-tenant"] = external
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = {doc["metadata"]["name"]: doc for doc in yaml.safe_load_all(result.stdout)
                if doc and doc["kind"] in ("ConfigMap", "Deployment")}
        cfg = yaml.safe_load(docs["base-subscription-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["services"]["base-tenant"], external)
        pod = docs["base-subscription"]["spec"]["template"]["spec"]
        self.assertIn(external, pod["initContainers"][0]["args"][2:])

    def test_storage_clients_and_capacity_routing(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["sharedNamespace"] = "storage-test"
        values["shared"]["storagePrefixes"] = ["https://cdn.example/files/"]
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(result.stdout) if o}
        def config(name):
            return yaml.safe_load(docs["ConfigMap", name + "-config"]["data"]["config.yaml"])
        device = config("base-device")
        self.assertEqual(device["services"]["base-artifact"], "base-artifact:10014")
        self.assertEqual(device["extra"]["artifactOrigin"], "https://dev-example-com.s3.example.internal")
        artifact = config("base-artifact")["extra"]
        self.assertIn("video_compose", [p["code"] for p in artifact["initProcessors"]["data"]])
        policy = next(p for p in artifact["initCallerPolicies"]["data"] if p["callerService"] == "base-device")
        self.assertEqual(policy["allowedOperationCodes"], ["video_compose"])
        self.assertEqual(policy["allowedTargetPrefixes"], ["video-compose"])
        static = config("base-static")
        self.assertIn("base-subscription.dev-base.svc.", static["services"]["base-subscription"])
        self.assertEqual(static["extra"]["storage"]["platform"]["bucket"]["publicDir"], "public")
        for name in ("base-iam", "base-user", "base-tenant", "base-static", "base-dataset", "base-device", "base-analysis", "platform-base-iam"):
            if ("Deployment", name) not in docs:
                continue
            cfg = config(name)
            self.assertIn("base-static.dev-base.svc.", cfg["services"]["base-static"])
            store = cfg["data"]["objectStore"]
            self.assertEqual(store["service"], "base-iam" if name == "platform-base-iam" else name)
            self.assertEqual(store["mode"], "static")
            self.assertNotIn("secretKey", store)
            self.assertTrue(store["s3Presign"]["confirmTemporary"])
            self.assertEqual(store["s3Presign"]["matchPrefixes"], ["static://managed/" + store["service"], "https://cdn.example/files/"])
        ingress = docs["NetworkPolicy", "base-static"]["spec"]["ingress"]
        rule, = [r for r in ingress if any("namespaceSelector" in x and "podSelector" in x for x in r["from"])]
        self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": 10004}])
        peer, = rule["from"]
        self.assertEqual(peer["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"], "storage-test")
        consumers = yaml.safe_load((CHART.parent / "shared/catalog.yaml").read_text())
        expected = {"shared-" + name for name, spec in consumers.items() if "base-static" in spec.get("dependencies", {})}
        self.assertEqual(set(peer["podSelector"]["matchExpressions"][0]["values"]), expected)
        for selector in ("static://managed", "static://managed/shared-ai"):
            values["shared"]["storagePrefixes"] = [selector]
            invalid = render("dev-base", values)
            self.assertNotEqual(invalid.returncode, 0)
            self.assertIn("shared.storagePrefixes", invalid.stderr)

    def test_subscription_clients_and_cross_namespace_policy(self):
        # 接入点、调用清单、网络授权和实际渲染必须一致，不能把订阅反向加入启动等待图。
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        values["clusterDomain"] = "cluster.test"
        values["sharedNamespace"] = "dev-applications"
        result = render("dev-base", values)
        self.assertEqual(result.returncode, 0, result.stderr)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(result.stdout) if d}
        clients = set()
        for group in ("base", "shared"):
            registered = set()
            for src in (ROOT / "backend" / group).glob("*/internal/server/*.go"):
                if not src.name.endswith("_test.go") and re.search(r"\.(?:WithTenantValidity|WithTenantContinuity)\(", src.read_text()):
                    registered.add(src.parents[2].name)
            catalog = yaml.safe_load((CHART.parent / group / "catalog.yaml").read_text())
            self.assertEqual(registered, {name for name, spec in catalog.items() if spec.get("tenantValidity")})
            clients.update(group + "-" + name for name in registered)

        for (kind, name), doc in docs.items():
            if kind != "Deployment":
                continue
            cfg = yaml.safe_load(docs["ConfigMap", name + "-config"]["data"]["config.yaml"])
            self.assertEqual(cfg["project"], "oipivot-dev")
            if name in clients:
                address = cfg["services"]["base-subscription"]
                self.assertEqual(address, "base-subscription.dev-base.svc.cluster.test:10011")
                self.assertNotIn(address, doc["spec"]["template"]["spec"]["initContainers"][0]["args"])
            else:
                self.assertNotIn("base-subscription", cfg.get("services", {}))
            if name == "base-subscription":
                self.assertCountEqual(cfg["tenantValidity"]["allowedIssuers"], clients)
                self.assertEqual(set(cfg["tenantValidity"]), {"allowedIssuers"})
        rule = docs["NetworkPolicy", "base-subscription"]["spec"]["ingress"][-1]
        self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": 10011}])
        source, = rule["from"]
        self.assertEqual(source["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"], "dev-applications")
        expression, = source["podSelector"]["matchExpressions"]
        self.assertEqual(expression["key"], "app.kubernetes.io/name")
        self.assertEqual(expression["operator"], "In")
        self.assertCountEqual(expression["values"], [n for n in clients if n.startswith("shared-")])

    def test_subscription_narrowed_allowlist(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        for clients, disabled in [(["base-audit", "shared-member"], False), (["base-audit"], False),
                                  (["base-audit", "shared-member"], True)]:
            values["tenantValidity"] = {"disabled": disabled}
            values["services"]["subscription"]["config"]["tenantValidity"] = {"allowedIssuers": clients}
            result = render("dev-base", values)
            self.assertEqual(result.returncode, 0, result.stderr)
            docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(result.stdout) if d}
            cfg = yaml.safe_load(docs["ConfigMap", "base-subscription-config"]["data"]["config.yaml"])
            self.assertEqual(cfg["tenantValidity"]["allowedIssuers"], clients)
            self.assertEqual(cfg["tenantValidity"]["disabled"], disabled)
            incoming = docs["NetworkPolicy", "base-subscription"]["spec"]["ingress"]
            grants = [r for r in incoming if {"protocol": "TCP", "port": 10011} in r.get("ports", [])
                      and "namespaceSelector" in r["from"][0]]
            if disabled or "shared-member" not in clients:
                self.assertFalse(grants)
                continue
            source, = grants[0]["from"]
            self.assertEqual(source["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"], "dev-shared")
            self.assertEqual(source["podSelector"]["matchExpressions"][0]["values"], ["shared-member"])

    def test_subscription_external_or_explicitly_disabled(self):
        values = {"shared": {"mysql": "mysql:3306", "auditProject": "dev"}, "services": {"audit": {"enabled": True}}}
        self.assertIn("subscriptionAddress", render("dev-base", values).stderr)
        for source, expected in (({"tenantValidity": {"disabled": True}}, None),
                                 ({"subscriptionAddress": "remote:20111"}, "remote:20111")):
            result = render("dev-base", {**values, **source})
            self.assertEqual(result.returncode, 0, result.stderr)
            cfg = next(yaml.safe_load(doc["data"]["config.yaml"]) for doc in yaml.safe_load_all(result.stdout)
                       if doc and doc["metadata"]["name"] == "base-audit-config")
            self.assertEqual(cfg.get("services", {}).get("base-subscription"), expected)
            self.assertEqual(cfg.get("tenantValidity", {}).get("disabled", False), expected is None)

    def test_no_tenant_credentials_in_configmaps(self):
        # 即使没有启用任何服务，也不能让密钥进入 Helm release 的 values。
        self.assertIn("Secret", render("dev-base", {"tenantValidity": {"key": "TEST"}}).stderr)
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        for target, key in [(values.setdefault("tenantValidity", {}), "key"),
                            (values["services"]["audit"].setdefault("config", {}).setdefault("tenantValidity", {}), "key"),
                            (values["services"]["subscription"]["config"].setdefault("tenantValidity", {}), "key")]:
            target[key] = "TEST-DO-NOT-EMIT"
            result = render("dev-base", values)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Secret", result.stderr)
            self.assertNotIn("TEST-DO-NOT-EMIT", result.stdout + result.stderr)
            del target[key]

    def test_iam_roles(self):
        values = yaml.safe_load((CHART.parent / "examples/base-values.yaml").read_text())
        validity = {"mode": "header", "ttlSeconds": 120}
        values["project"] = "example-test"
        values["tenantValidity"] = validity
        values["platformIAM"]["config"] = {**values["platformIAM"]["config"], "tenantValidity": {"disabled": False}}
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
                self.assertEqual(tenant["project"], "example-test")
                self.assertEqual(tenant["tenantValidity"], {**validity, "key": "file:///run/base-secret/verifier.pem"})
                issuer = configs["base-subscription-config"]["tenantValidity"]
                self.assertEqual(issuer["key"], "file:///run/base-secret/signer.pem")
                self.assertIn("base-iam", issuer["allowedIssuers"])
                self.assertNotIn("allowedIssuers", tenant["tenantValidity"])
                self.assertEqual(tenant["services"]["base-subscription"], "base-subscription.dev-base.svc.cluster.local:10011")
                self.assertNotIn("tenantValidity", configs["base-user-config"])
                self.assertNotIn("tenantValidity", configs["base-tenant-config"])
                self.assertNotIn("base-subscription", configs["base-tenant-config"].get("services", {}))
                self.assertEqual(tenant.get("manageAuth"), {
                    "type": "iam", "addr": "platform-base-iam:10006" if local_platform else external,
                    "tenantID": "1000",
                })
                self.assertFalse(tenant["extra"].get("disable_join_openings", False))
                self.assertEqual(tenant["workflow"], {"hostPort": "temporal-frontend.temporal.svc:7233", "namespace": "dev-base"})
                if local_platform:
                    platform = configs["platform-base-iam-config"]
                    self.assertNotIn("workflow", platform)
                    self.assertEqual(platform["tenantValidity"], {"disabled": True})
                    self.assertNotIn("base-subscription", platform.get("services", {}))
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
