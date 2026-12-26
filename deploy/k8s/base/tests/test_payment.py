"""核对支付双 IAM、回调与内部交易 RPC 的部署边界。"""
import json
import re
import subprocess
import unittest
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[1]
HELM = ["helm", "template", "base", str(CHART), "-n", "dev-base"]
PAYMENT = ["--set", "services.payment.enabled=true,services.payment.employeeHost=tenant.test",
           "--set", "shared.mysql=mysql:3306,shared.redis=redis:6379,gateway.portalHosts[0]=member.test",
           "--set", "shared.services.base-iam=base-iam:10006,shared.services.platform-base-iam=platform-base-iam:10006",
           "--set", "shared.services.base-audit=base-audit:10012,shared.services.base-tenant=base-tenant:10017",
           "--set", "subscriptionAddress=base-subscription:10011"]
HOSTS = ["--set", "services.payment.platformHost=platform.test,services.payment.callbackHost=pay.test"]


def render(*args):
    text = subprocess.check_output([*HELM, *args], text=True)
    return {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(text) if d}


def rules(docs, action="apply"):
    value = docs["ConfigMap", "base-routes"]["data"][action + ".json"]
    return {rule["id"]: rule for rule in json.loads(value)["rules"]
            if rule["id"].startswith("base-payment-")}


def config(docs):
    return yaml.safe_load(docs["ConfigMap", "base-payment-config"]["data"]["config.yaml"])


class PaymentTest(unittest.TestCase):
    def test_disabled_and_route_removal(self):
        disabled = render(*HOSTS)
        self.assertNotIn(("Deployment", "base-payment"), disabled)
        self.assertEqual(len(rules(disabled)), 4)
        self.assertFalse(any(rule["enabled"] for rule in rules(disabled).values()))
        self.assertEqual(rules(disabled), rules(render(*PAYMENT, *HOSTS), "remove"))
        for opts, allowed in [
            ([], {"base-payment-portal"}),
            ([*HOSTS, "--set", "services.payment.routes.portal=false"], {"base-payment-manage", "base-payment-callback", "base-payment-alipay-authorize"}),
            ([*HOSTS, "--set", "services.payment.routes.manage=false,services.payment.routes.callback=false"], {"base-payment-portal"}),
        ]:
            with self.subTest(opts=opts):
                docs = render(*PAYMENT, *opts)
                self.assertSetEqual({key for key, rule in rules(docs).items() if rule["enabled"]}, allowed)
                self.assertEqual("callbackBaseURL" in config(docs).get("extra", {}), "base-payment-callback" in allowed)
        external = render(*PAYMENT, *HOSTS, "--set", "gateway.managed=false")
        self.assertNotIn(("ConfigMap", "base-routes"), external)
        self.assertNotIn("callbackBaseURL", config(external).get("extra", {}))

    def test_runtime_dependencies_and_exclusive_secret(self):
        docs = render(*PAYMENT, *HOSTS, "--set", "shared.services.base-static=base-static:10004")
        cfg = config(docs)
        self.assertEqual(cfg["server"]["grpc"]["mtls"], {
            "certFile": "/run/base-secret/service.crt",
            "keyFile": "/run/base-secret/service.key",
            "clientCAFile": "/run/base-secret/ca.crt",
        })
        self.assertEqual(cfg["manageAuth"], {
            "type": "iam", "addr": "platform-base-iam:10006", "tenantID": "1000",
        })
        self.assertEqual(cfg["portalAuth"], {"type": "iam", "addr": "base-iam:10006"})
        self.assertEqual(cfg["services"]["base-audit"], "base-audit:10012")
        self.assertEqual(cfg["services"]["base-tenant"], "base-tenant:10017")
        self.assertEqual(cfg["services"]["base-static"], "base-static:10004")
        self.assertEqual(cfg["services"]["base-subscription"], "base-subscription:10011")
        self.assertEqual(cfg["extra"], {"callbackBaseURL": "https://pay.test"})
        self.assertEqual(cfg["workflow"], {"hostPort": "temporal-frontend.temporal.svc:7233", "namespace": "dev-base"})
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertEqual(cfg["data"]["redis"], {"addr": "redis:6379", "db": 0, "isSingle": True})
        ports = docs["Service", "base-payment"]["spec"]["ports"]
        self.assertEqual({p["name"]: p["port"] for p in ports}, {"grpc": 10023, "manage": 11023, "portal": 12023})
        pod = docs["Deployment", "base-payment"]["spec"]["template"]["spec"]
        self.assertIn({"name": "OIPIVOT_REQUIRE_GRPC_MTLS", "value": "true"}, pod["containers"][0]["env"])
        self.assertEqual([v["secret"]["secretName"] for v in pod["volumes"] if "secret" in v], ["base-payment-runtime"])
        mounts = pod["containers"][0]["volumeMounts"]
        self.assertTrue(all(m["readOnly"] for m in mounts))
        self.assertEqual({m["mountPath"] for m in mounts if m["name"] == "credentials"},
                         {"/run/base-secret", "/etc/oipivot/payment/zz-90-secret.yaml"})

    def test_standalone_and_commerce_workflows(self):
        standalone = render(*PAYMENT, "--set", "shared.temporalNamespace=direct,shared.config.extra.owners.example=true")
        self.assertNotIn("extra", config(standalone))
        self.assertEqual(config(standalone)["workflow"]["namespace"], "direct")
        self.assertEqual(set(config(standalone)["services"]), {"base-audit", "base-tenant", "base-subscription"})
        gateway = {"from": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "gateway"}}}],
                   "ports": [{"protocol": "TCP", "port": p} for p in (11023, 12023)]}
        self.assertEqual(standalone["NetworkPolicy", "base-payment"]["spec"]["ingress"], [gateway])
        for namespace, extra in (("dev-shared", []), ("shop", ["--set", "sharedNamespace=shop"])):
            docs = render(*PAYMENT, "--set", "commerce.enabled=true,shared.temporalNamespace=other", *extra)
            self.assertEqual(config(docs)["workflow"]["namespace"], namespace)
            self.assertEqual(docs["NetworkPolicy", "base-payment"]["spec"]["ingress"], [gateway, {
                "from": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": namespace}},
                          "podSelector": {"matchExpressions": [{"key": "app.kubernetes.io/name", "operator": "In",
                                                               "values": ["shared-trade", "shared-finance"]}]}}],
                "ports": [{"protocol": "TCP", "port": 10023}],
            }])
        example = yaml.safe_load((CHART.parent / "examples/payment-owner-ingress.yaml").read_text())
        self.assertEqual(example["metadata"]["namespace"], "dev-base")
        self.assertEqual(example["spec"]["podSelector"], standalone["NetworkPolicy", "base-payment"]["spec"]["podSelector"])
        owner, = example["spec"]["ingress"]
        self.assertEqual(owner["ports"], [{"protocol": "TCP", "port": 10023}])
        self.assertEqual(set(owner["from"][0]), {"namespaceSelector", "podSelector"})

    def test_separate_sites_and_no_generic_payment_routes(self):
        docs = render(*PAYMENT, *HOSTS, "--set", "gateway.tenantSiteHosts[0]=tenant.test,gateway.platformSiteHosts[0]=platform.test")
        registered = json.loads(docs["ConfigMap", "base-routes"]["data"]["apply.json"])["rules"]
        self.assertEqual(len({r["id"] for r in registered}), len(registered))
        self.assertEqual({r["id"] for r in registered if r["enabled"]}, set(rules(docs)))
        self.assertTrue(all("template" not in rule for rule in rules(docs).values()))
        for invalid in ("gateway.platformSiteHosts[0]=tenant.test", "gateway.tenantSiteHosts[0]=platform.test",
                        "gateway.platformSiteHosts[0]=pay.test", "gateway.tenantSiteHosts[0]=pay.test",
                        "gateway.manageHosts[0]=*.test", "gateway.platformPortalHosts[0]=Platform.test",
                        "shared.services.platform-base-iam=base-iam:10006",
                        "services.payment.env[0].name=OIPIVOT_REQUIRE_GRPC_MTLS",
                        "services.payment.extraIngress[0].from[0].ipBlock.cidr=0.0.0.0/0",
                        "commerce.enabled=true,services.payment.shared.temporalNamespace=dev-base"):
            with self.subTest(invalid=invalid):
                proc = subprocess.run([*HELM, *PAYMENT, *HOSTS, "--set", invalid], capture_output=True, text=True)
                self.assertNotEqual(proc.returncode, 0)

    def test_shop_finance_and_merchant_rights_are_separate(self):
        root = CHART.parents[2]
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        staff = (root / "deploy/k8s/web/staff-http.yaml").read_text()
        member = (root / "deploy/docker/member-web/nginx.conf.template").read_text()
        self.assertNotIn("/api/base/payment/", member)
        self.assertNotIn("/api/shared/trade/manage/finance/", member)
        for route in ("finance/payouts/", "refund/owner/", "refund/limit/", "trade/differences/"):
            self.assertNotIn(route, staff)
        for service, filename, rpc, prefixes, count in (
            ("trade", "plus_service.proto", "/api.shared.trade.SharedTradeManagePlus/", ("finance/",), 13),
            ("payment", "plus_portal_service.proto", "/api.base.payment.BasePaymentPortalPlus/",
             ("trade/", "refund/", "finance/confirmation/"), 6),
        ):
            layer = "shared" if service == "trade" else "base"
            proto = (root / f"backend/api/{layer}/{service}/v1" / filename).read_text()
            role = "manage" if service == "trade" else "portal"
            base = f"/api/{layer}/{service}/{role}/"
            methods = [(method, path) for method, path in re.findall(
                r'rpc (\w+)\([^\n]+\{\s*option [^\n]+post:\s*"([^"]+)"', proto)
                       if path.startswith(tuple(base + p for p in prefixes))]
            self.assertEqual(len(methods), count)
            for method, path in methods:
                self.assertIn(rpc + method + "'", policies)
            for name in ("nginx.conf.template", "site.local.conf"):
                source = (root / "deploy/docker/tenant-web" / name).read_text()
                rules = [line.split()[2] for line in source.splitlines() if "location ~ ^" + base in line]
                for _, path in methods:
                    matches = [rule for rule in rules if re.fullmatch(rule, path)]
                    registered = yaml.safe_load(staff)[f"{layer}-{service}-post"]["finance"]
                    enabled = name == "nginx.conf.template" or path.removeprefix(base) in registered
                    self.assertEqual(len(matches), int(enabled), path)
                    if enabled:
                        block = source.split(matches[0])[1].split("set $")[0]
                        self.assertIn("limit_except POST { deny all; }", block)
                for denied in ("trade/refunds/review", "refund/owner/detail", "finance/payouts/execute",
                               "finance/refunds/create", "finance/confirmation/reuse"):
                    self.assertFalse(any(re.fullmatch(rule, base + denied) for rule in rules))

    def test_partner_and_merchant_grants_are_staff_only(self):
        root = CHART.parents[2]
        proto = (root / "backend/api/base/payment/v1/plus_portal_service.proto").read_text()
        methods = re.findall(r'rpc (\w+)\([^\n]+\{\s*option [^\n]+post:\s*"(/api/base/payment/portal/(?:partner|merchant)/[^"]+)"', proto)
        self.assertEqual(len(methods), 14)
        bills = {path for _, path in methods if "/merchant/bill/" in path}
        self.assertEqual(len(bills), 5)
        self.assertNotIn("merchant/bill/", (root / "deploy/k8s/web/staff-http.yaml").read_text())
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        for method, path in methods:
            self.assertEqual(policies.count("/api.base.payment.BasePaymentPortalPlus/" + method + "'"), 1)
            for name in ("nginx.conf.template", "site.local.conf"):
                source = (root / "deploy/docker/tenant-web" / name).read_text()
                patterns = [line.split()[2] for line in source.splitlines()
                            if "location ~ ^/api/base/payment/portal/" in line]
                matches = "location = " + path + " {" in source or any(re.fullmatch(pattern, path) for pattern in patterns)
                self.assertEqual(matches, name == "nginx.conf.template", path)
                if name == "nginx.conf.template" and path in bills:
                    bill = "/api/base/payment/portal/merchant/bill/"
                    regex = next(pattern for pattern in patterns if pattern.startswith("^" + bill))
                    self.assertIn("limit_except POST { deny all; }", source.split(regex)[1].split("set $")[0])
                    self.assertIn("location " + bill + " { return 404; }", source)
                    self.assertIsNone(re.fullmatch(regex, bill + "download"))
                self.assertFalse(any(re.fullmatch(pattern, "/api/base/payment/portal/merchant/grant/list")
                                     for pattern in patterns))

    def check_nginx_portal(self, routes):
        # 只接受有限枚举的 URI，展开非捕获分组与可选项，连同多出的路径一起比对。
        def expand(pattern):
            group = re.search(r"\(\?:([a-zA-Z0-9/_|-]+)\)(\?)?", pattern)
            if not group:
                self.assertRegex(pattern, r"^[a-zA-Z0-9/_-]+$")
                return {pattern}
            names = group[1].split("|") + ([""] if group[2] else [])
            return {p for name in names for p in expand(pattern[:group.start()] + name + pattern[group.end():])}

        prefix = "/api/base/payment/portal/"
        staff = yaml.safe_load((CHART.parent / "web/staff-http.yaml").read_text())["base-payment-post"]
        self.assertEqual(staff, {"port": 12023, "finance": ["finance/confirmation/confirm", "finance/confirmation/get"]})
        independent = [prefix + path for path in staff["finance"]]
        for name, allowed in (("nginx.conf.template", routes), ("site.local.conf", independent)):
            source = (CHART.parents[2] / "deploy/docker/tenant-web" / name).read_text()
            self.assertIn("location " + prefix + " { return 404; }", source)
            actual = []
            for block in re.split(r"(?m)^\s*location ", source)[1:]:
                rule = block.split(" {", 1)[0]
                if prefix not in rule:
                    continue
                if rule.startswith(prefix):
                    self.assertEqual(block.splitlines()[0], rule + " { return 404; }")
                    continue
                body = block.split("\n    }", 1)[0]
                self.assertIn("limit_except POST { deny all; }", body)
                self.assertIn("set $service base-payment:12023;", body)
                self.assertIn("proxy_pass http://$service;", body)
                if rule.startswith("= "):
                    actual.append(rule[2:])
                else:
                    self.assertTrue(rule.startswith("~ ^") and rule.endswith("$"), rule)
                    actual.extend(expand(rule[3:-1]))
            self.assertCountEqual(actual, allowed, name)

    def test_payment_http_only(self):
        docs = render(*PAYMENT, *HOSTS)
        routes = {name: r["value"] for name, r in rules(docs).items()}
        api = CHART.parents[2] / "backend/api/base/payment/v1"
        paths = [p for file in api.glob("*service.proto") for p in re.findall(r'post\s*:\s*"([^"]+)"', file.read_text())]
        self.assertCountEqual(paths, routes["base-payment-portal"]["uris"] + routes["base-payment-manage"]["uris"])
        self.check_nginx_portal(routes["base-payment-portal"]["uris"])
        self.assertEqual(routes["base-payment-manage"]["uris"], ["/api/base/payment/manage/" + path for path in ("merchant/use/review", "order/inspect", "partner/approve", "partner/exit", "partner/list")])
        for role, host, port in (("manage", "platform.test", 11023), ("portal", "tenant.test", 12023), ("callback", "pay.test", 12023)):
            route = routes["base-payment-" + role]
            self.assertEqual(route["hosts"], [host])
            self.assertEqual(route["methods"], ["POST"])
            self.assertIn(["scheme", "==", "https"], route["vars"])
            self.assertEqual(route["upstream"]["nodes"], [
                {"host": "base-payment.dev-base.svc.cluster.local", "port": port, "weight": 1},
            ])
            filt, = route["plugins"]["serverless-pre-function"]["functions"]
            self.assertIn("ngx.req.clear_header", filt)
            kept = set(re.findall(r'\["([^"]+)"\]=true', filt))
            self.assertFalse({"x-md-global-identity", "x-md-global-service-id", "x-md-global-staff-id", "x-md-global-app"} & kept)
            self.assertEqual("authorization" in kept, role != "callback")
            self.assertEqual("x-md-global-tenantid" in kept, role == "portal")
            if role == "portal":
                self.assertEqual(set(re.findall(r'app ~= "([^"]+)"', filt)), {"workspace-app", "personal", "console"})
                self.assertIn('then app = "workspace" end', filt)
                self.assertIn('ngx.req.set_header("X-Md-Global-App", app)', filt)
            if role == "manage":
                self.assertIn('ngx.req.set_header("X-Md-Global-App", "platform")', filt)
                self.assertIn('ngx.req.set_header("X-Md-Global-Tenantid", "1000")', filt)
            if role == "callback":
                self.assertTrue({"stripe-signature", "wechatpay-serial", "wechatpay-nonce", "wechatpay-signature",
                                 "wechatpay-signature-type", "wechatpay-timestamp"} <= kept)
                self.assertNotIn("x-md-global-", filt)
        callback = routes["base-payment-callback"]
        prefix = "/api/base/payment/callback/"
        self.assertEqual(callback["uris"], [prefix + "*"])
        field, op, pattern = callback["vars"][1]
        self.assertEqual((field, op), ("request_uri", "~~"))
        applyment = "wechat/partner-applyment"
        redirect = routes["base-payment-alipay-authorize"]
        self.assertEqual(redirect["hosts"], ["pay.test"])
        self.assertEqual(redirect["methods"], ["GET"])
        self.assertEqual(redirect["upstream"], callback["upstream"])
        # 授权回跳有一次性查询参数。仅 GET 路由覆盖全局安全模板，不影响其他支付入口。
        self.assertEqual(set(callback["plugins"]), {"serverless-pre-function"})
        self.assertEqual(redirect["plugins"], {
            **callback["plugins"],
            "response-rewrite": {"headers": {"set": {
                "Referrer-Policy": "no-referrer",
                "Cache-Control": "no-store",
            }}},
        })
        self.assertEqual(redirect["vars"][0], ["scheme", "==", "https"])
        target = prefix + "alipay/authorize"
        self.assertEqual(redirect["uris"], [target])
        field, op, check = redirect["vars"][1]
        self.assertEqual((field, op), ("request_uri", "~~"))
        self.assertRegex(target + "?state=test&app_auth_code=sample", check)
        for path in (target, target + "?", target + "?x=" + "a" * 4095, prefix + "alipay/revoke?x=1",
                     target + "/?x=1", prefix + "alipay%2Fauthorize?x=1"):
            self.assertNotRegex(path, check)
        gateway = yaml.safe_load((CHART.parent / "gateway/values.yaml").read_text())
        log = gateway["apisix"]["apisix"]["nginx"]["logs"]["accessLogFormat"]
        self.assertIn("$uri ", log)
        self.assertNotRegex(log, r"\$(?:request(?:_uri)?\b|args|arg_|http_referer|upstream_uri|query_string)")
        for path in ("ch-WX_1/1", "seller/241", "wechat/1", applyment, "alipay/revoke"):
            self.assertRegex(prefix + path, pattern)
        for path in (
            "alipay/authorize", "alipay/authorize?state=example", "alipay/revoke?x=1", "alipay/revoke/",
            "ch", "ch/0", "ch/01", "ch/-2", "ch/1/x", "../portal", "a" * 16 + "/2", "ch%2F2/1", "ch/1?x=2",
            "wechat/partner", "Wechat/partner-applyment", "wechat%2Fpartner-applyment", "wechat//partner-applyment",
            "other/partner-applyment", "extra/" + applyment, applyment + "/", applyment + "/1", applyment + "?x=2",
        ):
            self.assertNotRegex(prefix + path, pattern)

    def test_invalid_hosts_and_inline_credentials_fail_closed(self):
        for invalid, error in [
            ("callbackHost=tenant.test", "具体小写域名"),
            ("callbackHost=member.test", "具体小写域名"),
            ("callbackHost=platform.test", "具体小写域名"),
            ("platformHost=*.test", "具体小写域名"),
            ("callbackHost=pay.test/extra", "具体小写域名"),
            ("config.data.secret=unsafe", "运行时 Secret"),
            ("config.data.database.source=unsafe", "运行时 Secret"),
            ("config.extra.owners.shared-trade.tenants[0]=seller", "运行时 Secret"),
            ("config.portalAuth.tenantID=1000", "运行时 Secret"),
        ]:
            with self.subTest(invalid=invalid):
                proc = subprocess.run([*HELM, *PAYMENT, *HOSTS, "--set", "services.payment." + invalid],
                                      capture_output=True, text=True)
                self.assertNotEqual(proc.returncode, 0)
                self.assertIn(error, proc.stderr)
                self.assertNotIn("unsafe", proc.stderr)
