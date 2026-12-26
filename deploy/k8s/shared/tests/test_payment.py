"""核对支付双 IAM、回调与内部交易 RPC 的部署边界。"""
import json
import re
import subprocess
import unittest
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[1]
HELM = ["helm", "template", "shared", str(CHART), "-n", "dev-shared"]
PAYMENT = ["--set", "services.payment.enabled=true,services.payment.image=shared-payment:test",
           "--set", "redis.address=redis:6379,gateway.manageHost=tenant.test,gateway.portalHost=member.test"]
HOSTS = ["--set", "services.payment.platformHost=platform.test,services.payment.callbackHost=pay.test"]


def render(*args):
    text = subprocess.check_output([*HELM, *args], text=True)
    return {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(text) if d}


def rules(docs, action="apply"):
    value = docs["ConfigMap", "shared-routes"]["data"][action + ".json"]
    return {rule["id"]: rule for rule in json.loads(value)["rules"]
            if rule["id"].startswith("shared-payment-")}


def config(docs):
    return yaml.safe_load(docs["ConfigMap", "shared-payment-config"]["data"]["config.yaml"])


class PaymentTest(unittest.TestCase):
    def test_disabled_and_route_removal(self):
        disabled = render(*HOSTS)
        self.assertNotIn(("Deployment", "shared-payment"), disabled)
        self.assertEqual(len(rules(disabled)), 4)
        self.assertFalse(any(rule["enabled"] for rule in rules(disabled).values()))
        self.assertEqual(rules(disabled), rules(render(*PAYMENT, *HOSTS), "remove"))
        for opts, allowed in [
            ([], {"shared-payment-portal"}),
            ([*HOSTS, "--set", "services.payment.routes.portal=false"], {"shared-payment-manage", "shared-payment-callback", "shared-payment-alipay-authorize"}),
            ([*HOSTS, "--set", "services.payment.routes.manage=false,services.payment.routes.callback=false"], {"shared-payment-portal"}),
        ]:
            with self.subTest(opts=opts):
                docs = render(*PAYMENT, *opts)
                self.assertSetEqual({key for key, rule in rules(docs).items() if rule["enabled"]}, allowed)
                self.assertEqual("callbackBaseURL" in config(docs).get("extra", {}), "shared-payment-callback" in allowed)
        external = render(*PAYMENT, *HOSTS, "--set", "gateway.managed=false")
        self.assertNotIn(("ConfigMap", "shared-routes"), external)
        self.assertNotIn("callbackBaseURL", config(external).get("extra", {}))

    def test_runtime_dependencies_and_exclusive_secret(self):
        docs = render(*PAYMENT, *HOSTS, "--set", "baseNamespace=b,clusterDomain=test.local")
        cfg = config(docs)
        self.assertEqual(cfg["server"]["grpc"]["mtls"], {
            "certFile": "/run/service-secret/service.crt",
            "keyFile": "/run/service-secret/service.key",
            "clientCAFile": "/run/service-secret/ca.crt",
        })
        self.assertEqual(cfg["manageAuth"], {
            "type": "iam", "addr": "platform-base-iam.b.svc.test.local:10006", "tenantID": "1000",
        })
        self.assertEqual(cfg["portalAuth"], {"type": "iam", "addr": "base-iam.b.svc.test.local:10006"})
        self.assertEqual(cfg["services"]["base-audit"], "base-audit.b.svc.test.local:10012")
        self.assertEqual(cfg["services"]["base-tenant"], "base-tenant.b.svc.test.local:10017")
        self.assertEqual(cfg["services"]["base-static"], "base-static.b.svc.test.local:10004")
        self.assertEqual(cfg["services"]["base-subscription"], "base-subscription.b.svc.test.local:10011")
        self.assertEqual(cfg["extra"], {"callbackBaseURL": "https://pay.test"})
        self.assertEqual(cfg["workflow"], {"hostPort": "temporal-frontend.temporal.svc:7233", "namespace": "dev-shared"})
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertEqual(cfg["data"]["redis"], {"addr": "redis:6379", "db": 1, "isSingle": True})
        ports = docs["Service", "shared-payment"]["spec"]["ports"]
        self.assertEqual({p["name"]: p["port"] for p in ports}, {"grpc": 10111, "manage": 11111, "portal": 12111})
        pod = docs["Deployment", "shared-payment"]["spec"]["template"]["spec"]
        self.assertIn({"name": "OIPIVOT_REQUIRE_GRPC_MTLS", "value": "true"}, pod["containers"][0]["env"])
        self.assertEqual([v["secret"]["secretName"] for v in pod["volumes"] if "secret" in v], ["shared-payment-runtime"])
        mounts = pod["containers"][0]["volumeMounts"]
        self.assertTrue(all(m["readOnly"] for m in mounts))
        self.assertEqual({m["mountPath"] for m in mounts if m["name"] == "credentials"},
                         {"/run/service-secret", "/etc/oipivot/payment/zz-90-secret.yaml"})

    def test_trade_finance_is_staff_only(self):
        root = CHART.parents[2]
        proto = (root / "backend/api/shared/payment/v1/plus_portal_service.proto").read_text()
        prefix = "/api/shared/payment/portal/trade/"
        paths = [s for s in re.findall(r'post\s*:\s*"([^"]+)"', proto) if s.startswith(prefix)]
        self.assertEqual(len(paths), 11)
        for name in ("nginx.conf.template", "site.local.conf"):
            source = (root / "deploy/docker/tenant-web" / name).read_text()
            regex = next(line.split()[2] for line in source.splitlines() if "location ~ ^" + prefix in line)
            for path in paths:
                enabled = name == "nginx.conf.template" or "/payouts/" not in path
                self.assertEqual(bool(re.fullmatch(regex, path)), enabled, path)
            self.assertIn("limit_except POST { deny all; }", source.split(regex)[1].split("set $")[0])
            self.assertIn("location " + prefix + " { return 404; }", source)
            self.assertIsNone(re.fullmatch(regex, prefix + "refunds/create"))
            self.assertIsNone(re.fullmatch(regex, prefix + "payouts/execute"))
        self.assertNotIn("trade/payouts/", (root / "deploy/k8s/web/staff-http.yaml").read_text())
        self.assertNotIn("/api/shared/payment/", (root / "deploy/docker/member-web/nginx.conf.template").read_text())
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        for method in ("ListTradePayments", "ListTradeRefunds", "ReviewTradeRefund", "ListTradeDifferences", "ReviewTradeDifference",
                       "ListExternalPayoutReviews", "GetExternalPayoutDetail", "PreparePayoutEvidence", "PreviewPayoutEvidence",
                       "SubmitPayoutEvidence", "ReviewPayoutEvidence"):
            self.assertEqual(policies.count("/api.shared.payment.SharedPaymentPortalPlus/" + method + "'"), 1)

    def test_refund_settings_are_console_only(self):
        root = CHART.parents[2]
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        staff = (root / "deploy/k8s/web/staff-http.yaml").read_text()
        prefix = "/api/shared/payment/portal/refund/"
        for name in ("nginx.conf.template", "site.local.conf"):
            source = (root / "deploy/docker/tenant-web" / name).read_text()
            regex = next(line.split()[2] for line in source.splitlines() if "location ~ ^" + prefix in line)
            self.assertIn("limit_except POST { deny all; }", source.split(regex)[1].split("set $")[0])
            self.assertIn("location " + prefix + " { return 404; }", source)
            for item, menu, resource in (("owner", "trade-finance", "ShopRefundOwner"), ("limit", "payment-partner", "RefundLimit")):
                self.assertNotIn("refund/" + item + "/", staff)
                for action, level, operation in (("detail", "read", "Get"), ("set", "manage", "Set")):
                    path = prefix + item + "/" + action
                    self.assertTrue(re.fullmatch(regex, path), path)
                    method = "/api.shared.payment.SharedPaymentPortalPlus/" + operation + resource
                    self.assertEqual(policies.count(f"('{menu}', '{level}', '{method}'"), 1)
                self.assertFalse(re.fullmatch(regex, prefix + item + "/list"))

    def test_partner_and_merchant_grants_are_staff_only(self):
        root = CHART.parents[2]
        proto = (root / "backend/api/shared/payment/v1/plus_portal_service.proto").read_text()
        methods = re.findall(r'rpc (\w+)\([^\n]+\{\s*option [^\n]+post:\s*"(/api/shared/payment/portal/(?:partner|merchant)/[^"]+)"', proto)
        self.assertEqual(len(methods), 14)
        bills = {path for _, path in methods if "/merchant/bill/" in path}
        self.assertEqual(len(bills), 5)
        self.assertNotIn("merchant/bill/", (root / "deploy/k8s/web/staff-http.yaml").read_text())
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        for method, path in methods:
            self.assertEqual(policies.count("/api.shared.payment.SharedPaymentPortalPlus/" + method + "'"), 1)
            for name in ("nginx.conf.template", "site.local.conf"):
                source = (root / "deploy/docker/tenant-web" / name).read_text()
                patterns = [line.split()[2] for line in source.splitlines()
                            if "location ~ ^/api/shared/payment/portal/" in line]
                matches = "location = " + path + " {" in source or any(re.fullmatch(pattern, path) for pattern in patterns)
                self.assertEqual(matches, name == "nginx.conf.template" or path not in bills, path)
                if name == "nginx.conf.template" and path in bills:
                    bill = "/api/shared/payment/portal/merchant/bill/"
                    regex = next(pattern for pattern in patterns if pattern.startswith("^" + bill))
                    self.assertIn("limit_except POST { deny all; }", source.split(regex)[1].split("set $")[0])
                    self.assertIn("location " + bill + " { return 404; }", source)
                    self.assertIsNone(re.fullmatch(regex, bill + "download"))
                self.assertFalse(any(re.fullmatch(pattern, "/api/shared/payment/portal/merchant/grant/list")
                                     for pattern in patterns))

    def test_payment_http_only(self):
        docs = render(*PAYMENT, *HOSTS)
        routes = {name: r["value"] for name, r in rules(docs).items()}
        api = CHART.parents[2] / "backend/api/shared/payment/v1"
        paths = [p for file in api.glob("*service.proto") for p in re.findall(r'post\s*:\s*"([^"]+)"', file.read_text())]
        self.assertCountEqual(paths, routes["shared-payment-portal"]["uris"] + routes["shared-payment-manage"]["uris"])
        self.assertEqual(routes["shared-payment-manage"]["uris"], ["/api/shared/payment/manage/" + path for path in ("merchant/use/review", "order/inspect", "partner/approve", "partner/exit", "partner/list")])
        for role, host, port in (("manage", "platform.test", 11111), ("portal", "tenant.test", 12111), ("callback", "pay.test", 12111)):
            route = routes["shared-payment-" + role]
            self.assertEqual(route["hosts"], [host])
            self.assertEqual(route["methods"], ["POST"])
            self.assertIn(["scheme", "==", "https"], route["vars"])
            self.assertEqual(route["upstream"]["nodes"], [
                {"host": "shared-payment.dev-shared.svc.cluster.local", "port": port, "weight": 1},
            ])
            filt, = route["plugins"]["serverless-pre-function"]["functions"]
            self.assertIn("ngx.req.clear_header", filt)
            kept = set(re.findall(r'\["([^"]+)"\]=true', filt))
            self.assertFalse({"x-md-global-identity", "x-md-global-service-id", "x-md-global-staff-id"} & kept)
            self.assertEqual("authorization" in kept, role != "callback")
            self.assertEqual("x-md-global-tenantid" in kept, role == "portal")
            if role == "manage":
                self.assertIn('ngx.req.set_header("X-Md-Global-Tenantid", "1000")', filt)
            if role == "callback":
                self.assertTrue({"stripe-signature", "wechatpay-serial", "wechatpay-nonce", "wechatpay-signature",
                                 "wechatpay-signature-type", "wechatpay-timestamp"} <= kept)
                self.assertNotIn("x-md-global-", filt)
        callback = routes["shared-payment-callback"]
        prefix = "/api/shared/payment/callback/"
        self.assertEqual(callback["uris"], [prefix + "*"])
        field, op, pattern = callback["vars"][1]
        self.assertEqual((field, op), ("request_uri", "~~"))
        applyment = "wechat/partner-applyment"
        redirect = routes["shared-payment-alipay-authorize"]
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
