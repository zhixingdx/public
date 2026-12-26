"""用实际 Helm 输出核对成员站的 Docker 白名单、Portal 注册和上游。"""
import json
import re
import subprocess
import unittest
from collections import Counter, defaultdict
from pathlib import Path

import yaml

CHART = Path(__file__).resolve().parents[1]
SHARED = CHART.parent / "shared"
BACKEND = CHART.parents[2] / "backend"
HOST = "acme-m.dev.example.com"


def portal_methods(service, pattern):
    """从已注册的 Kratos 处理器读取 HTTP 方法，避免把查询一律视作 GET。"""
    api = BACKEND / "api/shared" / service / "v1"
    server = BACKEND / "shared" / service / "internal/server"
    registrations = "\n".join(f.read_text() for f in server.glob("*.go") if not f.name.endswith("_test.go"))
    for binding in api.glob("*_http.pb.go"):
        handlers = re.findall(r"func (Register\w+Portal(?:Plus)?HTTPServer)\((.*?)\n\}", binding.read_text(), re.DOTALL)
        for name, body in handlers:
            if name + "(" not in registrations:
                continue
            for method, path in re.findall(r'r\.Handle\("([A-Z]+)", "([^"]+)"', body):
                if re.match(pattern, path):
                    yield method, path


class MemberContractTest(unittest.TestCase):
    def expected_routes(self):
        nginx = (SHARED.parents[1] / "docker/member-web/nginx.conf.template").read_text()
        catalog = yaml.safe_load((SHARED / "catalog.yaml").read_text())
        shared = yaml.safe_load((SHARED / "http-routes.yaml").read_text())
        expected = defaultdict(set)
        counts = Counter()
        # frontend 的 public/ 是前缀，其他服务按锚定正则筛选。只取后端已注册的具体路径。
        locations = re.findall(r"^    location (?:~ )?(\^?/api/shared/([a-z-]+)/portal/\S+) \{(.*?)(?=^    location |^})",
                               nginx, re.MULTILINE | re.DOTALL)
        for pattern, service, block in locations:
            port = catalog[service]["ports"]["portal"]
            config = yaml.safe_load((BACKEND / "shared" / service / "configs/config.yaml").read_text())
            self.assertEqual(int(config["server"]["httpPortal"]["addr"].rsplit(":", 1)[1]), port, service)
            self.assertRegex(block, rf"\bshared-{service}:{port};")
            if service == "ai" and "/agentPublication/" in pattern:
                action = "agent-card.json" if "agent-card" in pattern else "a2a"
                method = "GET" if action == "agent-card.json" else "POST"
                self.assertIn("limit_except " + method, block)
                self.assertRegex("/api/shared/ai/portal/agentPublication/pub-1/" + action, pattern)
                self.assertNotRegex("/api/shared/ai/portal/agentPublication/x/y/" + action, pattern)
                self.assertIn(f'pubRoute.{method}("/{action}"', (BACKEND / "shared/ai/internal/server/agent.go").read_text())
                expected["publication", method].add("/api/shared/ai/portal/agentPublication/*")
                continue
            routes = list(portal_methods(service, pattern))
            self.assertTrue(routes, service)
            if service == "ai":
                paths = {path.split("/portal/")[1] for _, path in routes}
                self.assertEqual(paths, {"plaza/my/list", "plaza/my/detail", "conversation/my/list", "message/my/list", "run/my/detail"})
                self.assertLess(paths, set(shared["ai"]["portal"]["paths"]))
            elif service not in ("member", "content"):
                spec = shared[service]["portal"]
                self.assertEqual((spec["listener"], spec["upstreamPrefix"]), ("portal", "portal"))
                self.assertCountEqual([path for _, path in routes],
                                      [f"/api/shared/{service}/portal/{p}" for p in spec["paths"]])
            allowed = re.search(r"limit_except ([A-Z]+)", block)
            for method, path in routes:
                if allowed:
                    self.assertEqual(method, allowed[1], path)
                expected[service, method].add(path)
                counts[method] += 1
        # 履约批次查询和延期决定已注册到交易 Portal。校验具体路径，避免总数掩盖错配。
        for action in ("batches", "extension"):
            self.assertIn(f"/api/shared/trade/portal/buyer/service/{action}", expected["trade", "POST"])
        self.assertEqual(expected["promotion", "POST"], {
            f"/api/shared/promotion/portal/plus/coupon/{method}" for method in ("available", "claim", "mine")
        })
        self.assertEqual(expected["invoice", "POST"], {
            f"/api/shared/invoice/portal/plus/member/{method}" for method in (
                "apply", "correct", "document", "download", "get", "inbox",
                "list", "listDocuments", "listTitles", "originals", "preview", "read",
                "saveTitle", "withdraw",
            )
        })
        self.assertEqual(expected["aftersale", "POST"], {
            f"/api/shared/aftersale/portal/plus/member/{method}" for method in (
                "agree", "disagree", "appeal", "withdrawPart", "preview", "open", "list", "get",
                "addEvidence", "confirmIntake", "rejectIntake", "withdraw",
            )
        })
        self.assertNotIn("/api/shared/trade/portal/buyer/afterSale/request", expected["trade", "POST"])
        self.assertEqual(counts, {"GET": 16, "POST": 250})
        self.assertEqual(len(expected), 24)
        return expected, catalog

    def test_cart_is_personal_and_post_only(self):
        docker = SHARED.parents[1] / "docker"
        shared = yaml.safe_load((SHARED / "http-routes.yaml").read_text())["cart"]
        self.assertEqual(set(shared), {"manage", "portal"})
        for role, port, files in (
            ("manage", 11120, ["tenant-web/nginx.conf.template", "tenant-web/site.local.conf"]),
            ("portal", 12120, ["member-web/nginx.conf.template"]),
        ):
            paths = ["plus/myCart/change", "plus/myCart/get"]
            self.assertEqual(shared[role], {"listener": role, "upstreamPrefix": role, "paths": paths})
            for template in files:
                nginx = (docker / template).read_text()
                rules = re.findall(r"^    location (?:~ )?(\^?/api/shared/cart/\S+) \{(.*?)^    \}", nginx, re.M | re.S)
                self.assertEqual(len(rules), 1, template)
                route, body = rules[0]
                self.assertEqual(route, f"^/api/shared/cart/{role}/plus/myCart/(?:change|get)$")
                self.assertIn("limit_except POST { deny all; }", body)
                self.assertIn(f"shared-cart:{port};", body)
                self.assertIn("proxy_pass_request_headers off;", nginx)
                self.assertNotRegex(nginx.lower(), r"proxy_set_header x-md-global-(staff|member|user)-?id\b")
                if role == "portal":
                    self.assertIn("proxy_set_header X-Md-Global-Identity $http_x_md_global_identity;", nginx)
                elif template.endswith(".template"):
                    for key in ("tenant", "realm"):
                        block = nginx.split("map $uri $resource_" + key + " {", 1)[1].split("}", 1)[0]
                        patterns = re.findall(r"~(\S+) \$http_x_md_global_(?:tenantid|realm);", block)
                        self.assertTrue(any(re.match(p, "/api/shared/cart/manage/" + paths[0]) for p in patterns))

    def test_member_portal_contract(self):
        expected, catalog = self.expected_routes()
        values = {"hosts": [HOST], "nginx": {"image": "example:test"},
                  "memberSite": {"enabled": True, "tenantID": "acme", "realm": "default"}}
        result = subprocess.run(["helm", "template", "web-acme", str(CHART), "-n", "demo-web", "-f", "-"],
                                input=json.dumps(values), text=True, capture_output=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        plan, = [doc["data"]["apply.json"] for doc in yaml.safe_load_all(result.stdout)
                 if doc and doc["kind"] == "ConfigMap" and "apply.json" in doc["data"]]
        seen = set()
        for rule in json.loads(plan)["rules"]:
            if not rule["enabled"]:
                continue
            value = rule["value"]
            if rule.get("template") == "web":
                self.assertNotIn("uris", value)
                continue
            self.assertEqual(value["hosts"], [HOST])
            self.assertIn(["scheme", "==", "https"], value["vars"])
            self.assertEqual(len(value["methods"]), 1)
            paths = value["uris"]
            self.assertTrue(paths)
            self.assertRegex(paths[0], r"^/api/shared/[a-z-]+/portal/")
            service = paths[0].split("/")[3]
            key = service, value["methods"][0]
            if service == "ai" and "/agentPublication/" in paths[0]:
                key = "publication", value["methods"][0]
                action = "agent-card[.]json" if key[1] == "GET" else "a2a"
                self.assertIn(["uri", "~~", "^/api/shared/ai/portal/agentPublication/[A-Za-z0-9_-]+/" + action + "$"], value["vars"])
                self.assertEqual(value["upstream"]["timeout"]["read"], 610)
                self.assertIn("a2a-version", value["plugins"]["serverless-pre-function"]["functions"][0])
            self.assertIn(key, expected)
            self.assertNotIn(key, seen)
            seen.add(key)
            self.assertCountEqual(paths, expected[key], key)
            self.assertEqual(value["upstream"]["retries"], 0)
            if service == "cart":
                self.assertEqual(key[1], "POST")
                lua = value["plugins"]["serverless-pre-function"]["functions"][0]
                self.assertIn('["x-md-global-identity"]=true', lua)
                self.assertNotRegex(lua.lower(), r"x-md-global-(staff|member|user)-?id")
                self.assertIn('set_header("X-Md-Global-Tenantid", "acme")', lua)
                self.assertIn('set_header("X-Md-Global-Realm", "default")', lua)
            if service == "project":
                self.assertEqual(value["upstream"]["timeout"]["read"], 610)
            self.assertEqual(value["upstream"]["nodes"], [{
                "host": f"shared-{service}.demo-shared.svc.cluster.local",
                "port": catalog[service]["ports"]["portal"], "weight": 1,
            }])
        self.assertEqual(seen, set(expected))


if __name__ == "__main__":
    unittest.main()
