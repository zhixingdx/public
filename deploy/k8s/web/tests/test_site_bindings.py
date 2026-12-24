"""验证成员站、员工站和普通 Web 的 Helm 发布边界。"""
import json
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml
from test_staff_site import CHART, SELLER, objects, plans, render, upgrade_chart

HOST = "acme-m.dev.example.com"
BINDING = {"enabled": True, "tenantID": "acme", "realm": "west"}
SITE = {"memberSite": BINDING, "hosts": [HOST]}


class MemberSiteTest(unittest.TestCase):
    def test_public_configuration(self):
        def mounted(env):
            docs = objects(None, nginx={"image": "member:test", "env": env}, **SITE)
            config = docs["web-acme-nginx"]["data"]
            template = docs["web-acme"]["spec"]["template"]
            mounts = template["spec"]["containers"][0]["volumeMounts"]
            self.assertIn("/usr/share/nginx/html/env.json", [m["mountPath"] for m in mounts])
            self.assertNotIn("html-tenant", config["nginx.conf"])
            self.assertIn('/env.json "private, no-store";', config["nginx.conf"])
            return json.loads(config["env.json"]), template["metadata"]["annotations"]["checksum/env"]

        public = {"tenantID": "acme", "realm": "west", "siteDomain": HOST,
                  "siteDomainSuffix": "dev.example.com", "apiBaseURL": "/api"}
        config, original = mounted(None)
        self.assertEqual(config, public)
        extra = {"extensions": {"catalogShops": [{"shopID": "local"}]}, "tenantValidity": "header"}
        extended, updated = mounted(extra)
        self.assertEqual(extended, {**public, **extra})
        self.assertNotEqual(original, updated)
        self.assertIn('/index.html "private, no-store";', objects()["web-acme-nginx"]["data"]["nginx.conf"])
        self.assertNotIn("$site_cache", objects(None)["web-acme-nginx"]["data"]["nginx.conf"])

    def test_gateway_isolation(self):
        rules, remove = plans(None, **SITE)
        self.assertEqual([r["id"] for r in rules], [r["id"] for r in remove])
        self.assertEqual(len(rules), len({r["id"] for r in remove}))
        self.assertFalse(any(r["enabled"] for r in remove))
        staff, _ = plans(SELLER, name="web-employee")
        self.assertTrue({r["id"] for r in rules}.isdisjoint({r["id"] for r in staff}))
        for rule in rules:
            if not rule["enabled"]:
                continue
            value = rule["value"]
            self.assertIn(["scheme", "==", "https"], value["vars"])
            if "template" in rule:
                self.assertIn("?!api", value["vars"][0][2])
                continue
            self.assertEqual(value["upstream"]["retries"], 0)
            plugins = value["plugins"]
            handler = plugins["serverless-pre-function"]["functions"][0]
            self.assertLess(handler.index("clear_header"), handler.index("set_header"))
            self.assertIn('set_header("X-Md-Global-Tenantid", "acme")', handler)
            self.assertIn('set_header("X-Md-Global-Realm", "west")', handler)
            self.assertIn('["x-md-global-identity"]=true', handler)
            self.assertNotIn("x-md-global-app", handler)
            self.assertNotIn("cookie", handler)
            self.assertEqual("idempotency-key" in handler, "/calendar/portal/my/" in value["uris"][0])
            self.assertIn("Set-Cookie", plugins["response-rewrite"]["headers"]["remove"])

    def test_page_routes_override_global_referrer_policy(self):
        for docs, policy in ((objects(SELLER), "no-referrer"), (objects(None, **SITE), "same-origin")):
            nginx = docs["web-acme-nginx"]["data"]["nginx.conf"]
            self.assertIn(f"add_header Referrer-Policy {policy} always;", nginx)
            rules = json.loads(docs["web-acme-routes"]["data"]["apply.json"])["rules"]
            page, = (rule for rule in rules if rule.get("template") == "web")
            self.assertEqual(page["value"]["plugins"], {
                "response-rewrite": {"headers": {"set": {"Referrer-Policy": policy}}},
            })
        self.assertNotIn("plugins", plans(None)[0][0]["value"])

    def test_standalone_pages_restrict_framing(self):
        for docs in (objects(SELLER), objects(None, **SITE)):
            nginx = docs["web-acme-nginx"]["data"]["nginx.conf"]
            self.assertIn("""add_header Content-Security-Policy "frame-ancestors 'self'" always;""", nginx)
            self.assertIn("add_header X-Frame-Options SAMEORIGIN always;", nginx)
        self.assertNotIn("frame-ancestors", objects(None)["web-acme-nginx"]["data"]["nginx.conf"])

    def test_reject_conflicting_values(self):
        self.assertNotEqual(render(SELLER, **SITE).returncode, 0)
        for host in ("acme-t.dev.example.com", "other-m.dev.example.com", "acme-m.local",
                     "acme-m.127.0.0.1", "*.dev.example.com"):
            with self.subTest(host=host):
                self.assertNotEqual(render(None, memberSite=BINDING, hosts=[host]).returncode, 0)
        for patch in ({"realm": ""}, {"enabled": "false"}, {"seller": True}, {"tenantID": "r:test"}):
            result = render(None, hosts=[HOST], memberSite={**BINDING, **patch})
            self.assertNotEqual(result.returncode, 0)
        for key in ("tenantID", "realm", "siteDomain", "siteDomainSuffix", "apiOrigin", "apiBaseURL", "tenantValidity"):
            env = {key: "cookie" if key == "tenantValidity" else "other"}
            result = render(None, nginx={"image": "member:test", "env": env}, **SITE)
            self.assertNotEqual(result.returncode, 0, key)
        self.assertNotEqual(render(None, **SITE, mode="s3", s3={"originHost": "test.local", "prefix": "v1"}).returncode, 0)
        self.assertEqual(render(None, hosts=["id-4162-m.dev.example.com"],
                                memberSite=dict(BINDING, tenantID="Ab")).returncode, 0)

    def test_site_cannot_be_silently_replaced(self):
        with upgrade_chart() as chart:
            old = objects(None, **SITE)["web-acme-routes"]
            self.assertEqual(render(None, chart=chart, oldRoutes=old, **SITE).returncode, 0)
            for staff in (None, SELLER):
                result = render(staff, chart=chart, oldRoutes=old)
                self.assertRegex(result.stderr, "保留原成员站|保留原域名")

    def test_packaged_chart_keeps_shared_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            subprocess.run(["helm", "package", str(CHART), "-d", tmp], check=True, capture_output=True)
            package, = Path(tmp).glob("web-*.tgz")
            sample = yaml.safe_load((CHART.parent / "examples/member-web-values.yaml").read_text())
            self.assertEqual(plans(None, **sample), plans(None, chart=package, **sample))


if __name__ == "__main__":
    unittest.main()
