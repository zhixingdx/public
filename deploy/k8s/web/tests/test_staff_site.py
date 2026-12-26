"""独立员工站从实际 Helm 渲染结果核对镜像目录、站点隔离和后端 HTTP 契约。"""
import json
import re
import shutil
import subprocess
import tempfile
import unittest
from contextlib import contextmanager
from pathlib import Path

import yaml

CHART = Path(__file__).resolve().parents[1]
K8S = CHART.parent
API = K8S.parents[1] / "backend/api"
HOST = "acme-t.dev.example.com"
STAFF = {"enabled": True, "tenantID": "acme", "realm": "default"}
SELLER = dict(STAFF, seller=True, finance=True, passwordChange=True)


def render(site=STAFF, name="web-acme", chart=CHART, namespace="test-web", **patch):
    values = {
        "hosts": [HOST], "nginx": {"image": "example:test", "env": {"language": "zh"}},
        "clusterDomain": "cluster.example", "staffSite": site, **patch,
    }
    return subprocess.run(
        ["helm", "template", name, str(chart), "--is-upgrade", "-n", namespace, "-f", "-"],
        input=json.dumps(values), text=True, capture_output=True, check=False,
    )


def gateway_config(*args):
    # 检查上游 Chart 实际生成的配置，避免字段放错 values 层级后被忽略。
    config = subprocess.check_output([
        "helm", "template", "gateway", str(K8S / "gateway"), "-n", "gateway",
        "--show-only", "charts/apisix/templates/configmap.yaml", *args,
    ], text=True)
    return yaml.safe_load(yaml.safe_load(config)["data"]["config.yaml"])


def objects(*args, **kwargs):
    result = render(*args, **kwargs)
    if result.returncode:
        raise AssertionError(result.stderr)
    return {o["metadata"]["name"]: o for o in yaml.safe_load_all(result.stdout) if o}


def plans(site=STAFF, name="web-acme", **kwargs):
    data = objects(site, name=name, **kwargs)[name + "-routes"]["data"]
    return [json.loads(data[action + ".json"])["rules"] for action in ("apply", "remove")]


def paths(rules):
    return {path for r in rules if r["enabled"] for path in r.get("value", {}).get("uris", [])}


@contextmanager
def upgrade_chart():
    # 离线模板没有 Kubernetes lookup。仅在临时 Chart 中把查询结果替换为上次发布的真实规则。
    with tempfile.TemporaryDirectory() as tmp:
        chart = Path(tmp) / "web"
        shutil.copytree(CHART, chart)
        tpl = chart / "templates/_site.tpl"
        content, count = re.subn(r"lookup .*? -}}", ".Values.oldRoutes -}}", tpl.read_text())
        if count != 1:
            raise AssertionError("请核对旧站点查询入口")
        tpl.write_text(content)
        yield chart


class StaffSiteTest(unittest.TestCase):
    def test_ingress_work_disks(self):
        pod = subprocess.check_output([
            "helm", "template", "gateway", str(K8S / "gateway"), "-n", "gateway",
            "--show-only", "charts/apisix/templates/deployment.yaml",
        ], text=True)
        gateway = yaml.safe_load(pod)["spec"]["template"]["spec"]["containers"][0]
        self.assertEqual(gateway["resources"]["requests"]["ephemeral-storage"], "256Mi")
        self.assertEqual(gateway["resources"]["limits"]["ephemeral-storage"], "4Gi")
        self.assertEqual(gateway_config()["nginx_config"]["http"]["client_max_body_size"], 0)
        for tmp, limit, patch in (("128Mi", "512Mi", {}), ("256Mi", "1Gi", {
                "tmpSizeLimit": "256Mi", "resources": {"limits": {"ephemeral-storage": "1Gi"}}})):
            docs = objects(nginx={"image": "example:test", **patch})
            pod = docs["web-acme"]["spec"]["template"]["spec"]
            app = pod["containers"][0]
            self.assertEqual(app["resources"], {
                "requests": {"cpu": "10m", "memory": "16Mi", "ephemeral-storage": "64Mi"},
                "limits": {"cpu": "250m", "memory": "96Mi", "ephemeral-storage": limit},
            })
            self.assertIn({"name": "tmp", "emptyDir": {"sizeLimit": tmp}}, pod["volumes"])
            self.assertIn({"name": "tmp", "mountPath": "/tmp"}, app["volumeMounts"])

    def test_roots_and_default_release(self):
        ordinary = objects(None)
        staff = objects()
        for docs, root in [(ordinary, "/usr/share/nginx/html"), (staff, "/usr/share/nginx/html-tenant")]:
            self.assertIn("root " + root + ";", docs["web-acme-nginx"]["data"]["nginx.conf"])
            pod = docs["web-acme"]["spec"]["template"]["spec"]
            mounts = pod["containers"][0]["volumeMounts"]
            self.assertIn(root + "/env.json", [m["mountPath"] for m in mounts])
        self.assertEqual(len(plans({})[0]), 1)
        apply, remove = plans(None, mode="s3", s3={"originHost": "bucket.example.com", "prefix": "build"})
        self.assertEqual((len(apply), len(remove), apply[0]["template"]), (1, 1, "web-s3"))
        self.assertNotIn("value", apply[0])

    def test_finance_and_seller_menus_follow_the_site_routes(self):
        for seller, finance in [(False, False), (True, False), (False, True), (True, True)]:
            site = dict(STAFF, seller=seller, finance=finance)
            config = objects(site, nginx={"image": "example:test", "env": {"extensions": {"tenantValidity": "header"}}})
            env = json.loads(config["web-acme-nginx"]["data"]["env.json"])
            self.assertEqual(env["extensions"], {
                "staffSeller": seller, "staffFinance": finance, "tenantValidity": "header",
            })
            routes = paths(plans(site)[0])
            self.assertEqual("/api/shared/trade/manage/subscription/seller/preview" in routes, seller)
            self.assertEqual("/api/base/payment/portal/finance/confirmation/confirm" in routes, finance)
        env = json.loads(objects(STAFF, nginx={"image": "example:test"})["web-acme-nginx"]["data"]["env.json"])
        self.assertEqual(env["extensions"], {"staffSeller": False, "staffFinance": False, "tenantValidity": "local"})
        for invalid in ({"staffSeller": True}, {"staffFinance": "true"}, "enabled"):
            result = render(STAFF, nginx={"image": "example:test", "env": {"extensions": invalid}})
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("extensions", result.stderr)

    def test_exact_methods_services_and_headers(self):
        rules, remove = plans(SELLER)
        self.assertEqual(len(rules), 16)
        self.assertEqual([r["id"] for r in rules], [r["id"] for r in remove])
        self.assertFalse(any(r["enabled"] for r in remove))
        self.assertEqual(len(paths(rules)), 169)
        self.assertEqual({p for p in paths(rules) if "/base/eval/portal/policy/" in p}, {
            "/api/base/eval/portal/policy/" + op for op in ("get", "preview", "apply")
        })
        starts = {f"/api/shared/ai/manage/run/{mode}/start" for mode in ("agent", "grounded")}
        long_rules = [r["value"] for r in rules if starts.intersection(r.get("value", {}).get("uris", []))]
        self.assertEqual(len(long_rules), 1)
        self.assertCountEqual(long_rules[0]["uris"], starts)
        self.assertEqual(long_rules[0]["methods"], ["POST"])
        self.assertEqual(long_rules[0]["upstream"]["timeout"]["read"], 120)
        self.assertFalse(any(p.startswith("/api/shared/cart/") for p in paths(rules)))
        scopes = [p for r in rules for p in r.get("value", {}).get("uris", []) if p.endswith("/shop/scope/list")]
        self.assertEqual(scopes, ["/api/shared/catalog/manage/shop/scope/list"])
        for rule in rules:
            value = rule["value"]
            self.assertIn(["scheme", "==", "https"], value["vars"])
            if rule.get("template") == "web":
                self.assertIn("?!api", value["vars"][0][2])
                self.assertEqual(rule["parameters"]["hosts"], [HOST])
                continue
            self.assertEqual(value["hosts"], [HOST])
            plugins = value["plugins"]
            lua = plugins["serverless-pre-function"]["functions"][0]
            self.assertIn("if err then return ngx.exit(400)", lua)
            self.assertLess(lua.index("clear_header"), lua.index("set_header"))
            self.assertIn('set_header("X-Md-Global-Tenantid", "acme")', lua)
            self.assertIn('set_header("X-Md-Global-Realm", "default")', lua)
            self.assertEqual(set(re.findall(r'app ~= "([^"]+)"', lua)), {"workspace-app", "personal", "console"})
            self.assertIn('then app = "workspace" end', lua)
            self.assertIn('set_header("X-Md-Global-App", app)', lua)
            self.assertNotIn('["cookie"]', lua)
            self.assertEqual(plugins["response-rewrite"]["headers"]["remove"], ["Set-Cookie"])
            self.assertEqual(value["upstream"]["retries"], 0)
            _, _, tier, service, listener, _ = value["uris"][0].split("/", 5)
            spec = yaml.safe_load((K8S / tier / "catalog.yaml").read_text())[service]
            self.assertEqual(listener, spec.get("employeeListener", "portal"))
            self.assertEqual(value["upstream"]["nodes"], [{
                "host": f"{tier}-{service}.test-{tier}.svc.cluster.example",
                "port": spec["ports"][listener], "weight": 1,
            }])
            proto = "\n".join(p.read_text() for p in (API / tier / service).rglob("*.proto"))
            method, = value["methods"]
            declared = set(re.findall(r'\b' + method.lower() + r'\s*:\s*"([^"]+)"', proto))
            for uri in value["uris"]:
                self.assertTrue(uri.startswith(f"/api/{tier}/{service}/{listener}/"))
                if uri == "/api/shared/ai/manage/agentPublication/*":
                    action = "agent-card[.]json" if method == "GET" else "a2a"
                    self.assertIn(["uri", "~~", "^/api/shared/ai/manage/agentPublication/[A-Za-z0-9_-]+/" + action + "$"], value["vars"])
                    self.assertIn("a2a-version", lua)
                    self.assertEqual(value["upstream"]["timeout"]["read"], 610)
                    continue
                self.assertIn(uri, declared)

    def test_roles_and_removal(self):
        buyer, remove = plans()
        seller, _ = plans(dict(STAFF, seller=True))
        finance, _ = plans(dict(STAFF, finance=True))
        full, cleanup = plans(SELLER)
        self.assertEqual(cleanup, remove)
        self.assertEqual([r["id"] for r in buyer], [r["id"] for r in full])
        self.assertEqual(sum(r["enabled"] for r in buyer), 14)
        shared = yaml.safe_load((K8S / "shared/http-routes.yaml").read_text())
        trade = "/api/shared/trade/manage/"
        subscription = {trade + p for p in shared["trade"]["manage"]["paths"] if p.startswith("subscription/")}
        personal = {"/api/shared/ai/manage/" + path for path in (
            "plaza/my/list", "plaza/my/detail", "conversation/my/list", "message/my/list",
            "run/my/detail", "run/list", "run/detail", "run/steps", "run/evidence",
            "run/readonly/prepare", "run/readonly/start", "run/readonly/detail",
            "run/knowledge/prepare", "run/knowledge/start", "run/knowledge/detail",
            "run/grounded/prepare", "run/grounded/start", "run/grounded/detail",
            "run/agent/prepare", "run/agent/start", "run/agent/detail",
            "run/trial/prepare", "run/trial/start", "run/trial/detail", "run/trial/cancel",
            "run/trial/compare", "run/trial/nominate", "run/trial/apply",
            "eval/prepare", "eval/start", "eval/detail", "eval/stop", "eval/material/open",
            "binding/list", "binding/history", "binding/assets", "binding/preview",
            "binding/draft", "binding/publish", "binding/manage", "binding/eligibility",
            "agentPublication/*", "listAgentGrants", "upsertAgentGrant", "translation/translate",
        )}
        project = {"project/" + operation for operation in (
            "readTenantSetting", "readAnswerEffects", "readProgressEffects", "listAssistantBindings", "updateTenantSetting",
            "capabilities", "listMyProjects", "detailMyProject", "createProject", "startProject",
            "previewPlan", "draftProgress", "askProject", "submitAnswerFeedback", "createWorkItem", "createDeliverable", "recordProgress",
        )}
        self.assertTrue(project <= set(shared["project"]["manage"]["paths"]))
        personal.update("/api/shared/project/manage/" + path for path in project)
        for name in ("credits/balance", "budget/list", "budget/set"):
            self.assertIn("/api/base/subscription/portal/" + name, paths(buyer))
        self.assertEqual({p for p in paths(buyer) if "/shared/" in p} - personal,
                         {p for p in subscription if "/seller/" not in p})
        self.assertIn("/api/base/subscription/portal/term/resourcePacks", paths(buyer))
        self.assertIn("/api/base/subscription/portal/term/current", paths(buyer))
        self.assertTrue(personal <= paths(buyer))
        self.assertTrue(subscription <= paths(seller))
        # 独立卖方站保留订阅经营范围，开店、主体核准、店铺授权和网点配置仍走管理入口。
        catalog = "/api/shared/catalog/manage/"
        seller_catalog = {
            "category/list", "listing/detail", "listing/enable", "listing/list", "listing/price/list",
            "listing/price/replace", "listing/save", "product/list", "product/publish", "product/version/detail",
            "product/version/list", "shop/list", "shop/product/apply", "shop/product/preview", "shop/product/resume",
            "shop/product/versions", "shop/scope/list", "subscription/draft/save", "subscription/plan/list", "uploadCredential",
        }
        self.assertEqual({p for p in paths(seller) if p.startswith(catalog)}, {catalog + p for p in seller_catalog})
        self.assertTrue(seller_catalog <= set(shared["catalog"]["manage"]["paths"]))
        self.assertNotIn(trade + "seller/gate/set", paths(seller))
        self.assertNotIn(trade + "seller/gate/checkDrain", paths(seller))
        self.assertFalse(any("/payment/portal/" in p for p in paths(seller)))
        self.assertEqual(paths(finance) - paths(buyer), {catalog + "shop/scope/list"} | {
            trade + "finance/" + p for p in ("payments/list", "refunds/list", "refunds/review")
        } | {
            "/api/base/payment/portal/finance/confirmation/" + p for p in ("confirm", "get")
        })
        self.assertEqual(paths(full) - (paths(seller) | paths(finance)), {"/api/base/iam/portal/password/change"})

    def test_staff_login_boundary(self):
        basic = paths(plans()[0])
        oauth = paths(plans(dict(STAFF, thirdPartyLogin=True))[0])
        self.assertEqual(oauth - basic, {
            "/api/base/iam/portal/oauth/third/authorize", "/api/base/iam/portal/oauth/third/loginByCode",
        })
        nginx = objects()["web-acme-nginx"]["data"]["nginx.conf"]
        self.assertIn("Referrer-Policy no-referrer", nginx)
        self.assertIn("access_log /dev/stdout site;", nginx)
        self.assertNotRegex(nginx, r"\$(?:request|args|http_referer)\b")
        for key in ("tenantID", "realm", "apiBaseURL"):
            result = render(nginx={"image": "employee:test", "env": {key: "other"}})
            self.assertIn("与员工站绑定冲突", result.stderr)

    def test_gateway_container_logs(self):
        config = gateway_config()
        self.assertNotIn("log-rotate", config.get("plugins", []))
        nginx = config["nginx_config"]
        self.assertEqual(nginx["http"]["access_log"], "/dev/stdout")
        self.assertEqual(nginx["error_log"], "/dev/stderr")
        self.assertFalse(nginx["stream"]["enable_access_log"])
        stream = gateway_config("--set", "apisix.apisix.nginx.logs.stream.enableAccessLog=true")
        self.assertEqual(stream["nginx_config"]["stream"]["access_log"], "/dev/stdout")

    def test_gateway_logs_only_normalized_paths(self):
        nginx = gateway_config()["nginx_config"]
        fields = set(re.findall(r"\$([a-z_]+)", nginx["http"]["access_log_format"]))
        self.assertTrue({"request_method", "uri", "status"} <= fields)
        self.assertTrue(fields <= {
            "remote_addr", "time_local", "host", "request_method", "uri", "server_protocol",
            "status", "body_bytes_sent", "request_time", "upstream_addr", "upstream_status", "upstream_response_time",
        })

    def test_site_binding_and_rule_ids(self):
        for tenant in ("Ab_1", "id-test", "office.a"):
            host = "id-" + tenant.encode().hex() + "-t.example.com"
            rules, _ = plans(dict(STAFF, tenantID=tenant), "a" * 32, hosts=[host])
            ids = {r["id"] for r in rules}
            self.assertEqual(len(ids), 16)
            self.assertTrue(all(len(i) <= 32 for i in ids))
        for patch in ({"enabled": False}, {"tenantID": "0"}, {"tenantID": 123}, {"realm": "bad\nrealm"},
                      {"seller": "false"}, {"finance": 1}, {"routePrefix": "-aa"}, {"routePrefix": "a" * 10}):
            with self.subTest(patch=patch):
                self.assertNotEqual(render(dict(STAFF, **patch)).returncode, 0)
        for patch in ({"namespace": "other"}, {"hosts": ["*.example.com"]}, {"hosts": ["acme-m.example.com"]},
                      {"hosts": [HOST, HOST]}, {"hosts": ["other-t.example.com"]},
                      {"mode": "s3", "s3": {"originHost": "bucket.example.com", "prefix": "web"}}):
            self.assertNotEqual(render(**patch).returncode, 0)

    def test_upgrade_preserves_existing_site(self):
        with upgrade_chart() as chart:
            old = objects()["web-acme-routes"]
            self.assertEqual(render(STAFF, chart=chart, oldRoutes=old).returncode, 0)
            self.assertIn("保留原员工站", render(None, chart=chart, oldRoutes=old).stderr)
            self.assertIn("保留原域名", render(STAFF, chart=chart, oldRoutes=old, hosts=["acme-t.test.org"]).stderr)
            ordinary = objects(None)["web-acme-routes"]
            self.assertEqual(render(None, chart=chart, oldRoutes=ordinary).returncode, 0)
            self.assertIn("普通站", render(STAFF, chart=chart, oldRoutes=ordinary).stderr)
            self.assertNotEqual(render(dict(STAFF, routePrefix="other")).returncode, 0)

    def test_adopt_only_existing_rule_ids(self):
        # 手工买方站只保存生效组。接管时不能碰其他站点同前缀的目录或财务路由。
        old = objects()["web-acme-routes"]
        groups = sorted(yaml.safe_load((CHART / "staff-http.yaml").read_text()))
        active, cleanup = plans()
        fixed = [r for r in active[1:] if not r["id"].startswith("a2a-")]
        self.assertEqual(len(groups), len(fixed))
        ids = {r["id"]: "prior-" + groups[i] for i, r in enumerate(fixed) if r["enabled"]}
        prior = set(ids.values())
        ids.update({r["id"]: r["id"] for r in active if r["id"].startswith("a2a-")})
        for key, rows in (("apply.json", active), ("remove.json", cleanup)):
            subset = [rows[0], *(dict(r, id=ids[r["id"]]) for r in rows[1:] if r["id"] in ids)]
            old["data"][key] = json.dumps({"rules": subset})
        with upgrade_chart() as chart:
            applied, removed = plans(STAFF, chart=chart, oldRoutes=old)
            self.assertEqual({r["id"] for r in applied[1:] if r["enabled"]}, set(ids.values()))
            self.assertEqual({r["id"] for r in removed if r["id"].startswith("prior-")}, prior)
            self.assertIn("旧修订无法回收", render(SELLER, chart=chart, oldRoutes=old).stderr)
            adopted = objects(STAFF, chart=chart, oldRoutes=old)["web-acme-routes"]
            self.assertEqual(render(SELLER, chart=chart, oldRoutes=adopted).returncode, 0)
            old["data"]["remove.json"] = json.dumps({"rules": cleanup})
            self.assertIn("回收清单不完整", render(STAFF, chart=chart, oldRoutes=old).stderr)


if __name__ == "__main__":
    unittest.main()
