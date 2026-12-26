"""检查 Shared Helm 的服务依赖与员工、成员路由。运行需要 Helm 和 PyYAML。"""
import json
import re
import subprocess
import unittest
from pathlib import Path

import yaml


CHART = Path(__file__).resolve().parents[1]


class SharedChartTest(unittest.TestCase):
    def test_eval_mtls_and_worker_are_optional_and_isolated(self):
        values = {
            "baseNamespace": "dev-foundation", "clusterDomain": "cluster.test",
            "temporal": {"address": "temporal.dev.svc:7233"},
            "gateway": {"managed": False}, "redis": {"address": "redis:6379"},
            "services": {name: {"enabled": True, "image": "example:test"} for name in ("ai", "studio")},
        }
        args = ["helm", "template", "shared", str(CHART), "-n", "dev-shared", "-f", "-"]

        def configs():
            rendered = subprocess.check_output(args, input=json.dumps(values), text=True)
            return {doc["metadata"]["name"]: yaml.safe_load(doc["data"]["config.yaml"])
                    for doc in yaml.safe_load_all(rendered) if doc and doc["kind"] == "ConfigMap"}

        default = configs()["shared-ai-config"]
        self.assertNotIn("base-eval", default["services"])
        self.assertNotIn("evalTLS", default["extra"])
        self.assertNotIn("workflow", default)
        # 没有评测配置的环境也能部署其他服务，且不应启用评测运行端。
        values["eval"] = None
        self.assertEqual(configs()["shared-ai-config"], default)
        values["eval"] = {"enabled": "false"}
        invalid = subprocess.run(args, input=json.dumps(values), text=True, capture_output=True)
        self.assertNotEqual(invalid.returncode, 0)
        self.assertIn("eval.enabled", invalid.stderr)
        values["eval"] = {"enabled": True}
        active = configs()
        ai = active["shared-ai-config"]
        self.assertEqual(ai["services"]["base-eval"], "base-eval.dev-foundation.svc.cluster.test:10022")
        self.assertEqual(ai["extra"]["evalTLS"], {
            "certFile": "/run/service-secret/eval.crt", "keyFile": "/run/service-secret/eval.key",
            "caFile": "/run/service-secret/eval-ca.crt", "serverName": "base-eval",
        })
        self.assertEqual(ai["workflow"], {"hostPort": "temporal.dev.svc:7233", "namespace": "dev-shared"})
        self.assertNotIn("base-model", ai["services"])
        self.assertNotIn("base-eval", active["shared-studio-config"]["services"])
        values["model"] = {"enabled": True}
        extra = configs()["shared-ai-config"]["extra"]
        self.assertEqual({extra[k]["serverName"] for k in ("modelTLS", "knowledgeTLS", "evalTLS")},
                         {"base-model", "base-knowledge", "base-eval"})
        values["eval"] = {"enabled": False}
        values["services"]["ai"]["config"] = {"extra": {"evalTargets": [{"key": "bad"}]}}
        invalid = subprocess.run(args, input=json.dumps(values), text=True, capture_output=True)
        self.assertNotEqual(invalid.returncode, 0)
        self.assertIn("eval.enabled", invalid.stderr)

    def test_storage_selectors_are_per_service(self):
        services = ("member", "content", "catalog", "operations", "studio", "ai", "assessment")
        values = {"gateway": {"managed": False}, "redis": {"address": "redis:6379"},
                  "services": {name: {"enabled": True, "image": "example:test"} for name in services},
                  "storagePrefixes": ["https://trusted.example/files/"]}
        args = ["helm", "template", "shared", str(CHART), "-n", "dev-shared", "-f", "-"]
        rendered = subprocess.check_output(args, input=json.dumps(values), text=True)
        configs = {doc["metadata"]["name"]: yaml.safe_load(doc["data"]["config.yaml"])
                   for doc in yaml.safe_load_all(rendered)
                   if doc and doc["kind"] == "ConfigMap" and "config.yaml" in doc["data"]}
        for name in services:
            service = "shared-" + name
            store = configs[service + "-config"]["data"]["objectStore"]
            self.assertEqual(store["service"], service)
            self.assertEqual(store["s3Presign"]["matchPrefixes"],
                             ["static://managed/" + service, "https://trusted.example/files/"])
        for selector in ("static://managed", "static://managed/shared-ai"):
            values["storagePrefixes"] = [selector]
            invalid = subprocess.run(args, input=json.dumps(values), text=True, capture_output=True)
            self.assertNotEqual(invalid.returncode, 0)
            self.assertIn("storagePrefixes", invalid.stderr)

    def test_ai_ingress_matches_gateway_and_registered_consumers(self):
        catalog = yaml.safe_load((CHART / "catalog.yaml").read_text())
        callers = {name for name, spec in catalog.items() if "shared-ai" in spec.get("dependencies", {})}
        self.assertEqual(callers, {"studio", "operations", "project", "facility", "assessment"})
        gateway = subprocess.check_output(
            ["helm", "template", "gateway", str(CHART.parent / "gateway"), "-n", "gateway",
             "--show-only", "charts/apisix/templates/deployment.yaml"], text=True)
        gateway_labels = yaml.safe_load(gateway)["spec"]["template"]["metadata"]["labels"]
        values = {
            "gateway": {"managed": False}, "redis": {"address": "redis:6379"},
            "services": {name: {"enabled": True, "image": "example:test"} for name in callers | {"ai"}},
        }
        args = ["helm", "template", "shared", str(CHART), "-n", "test-shared", "-f", "-"]
        for namespace, labels in (("gateway", gateway_labels), ("edge", {"app": "trusted-edge"})):
            with self.subTest(namespace=namespace):
                if namespace != "gateway":
                    values["gateway"].update(namespace=namespace, podLabels=labels)
                result = subprocess.check_output(args, input=json.dumps(values), text=True)
                docs = {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(result) if o}
                policy = docs["NetworkPolicy", "shared-ai-ingress"]["spec"]
                pod = docs["Deployment", "shared-ai"]["spec"]["template"]
                self.assertEqual(policy["podSelector"], {"matchLabels": pod["metadata"]["labels"]})
                self.assertEqual(policy["policyTypes"], ["Ingress"])
                http, grpc, project = policy["ingress"]
                self.assertEqual(http["from"], [{
                    "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": namespace}},
                    "podSelector": {"matchLabels": labels},
                }])
                self.assertCountEqual(http["ports"], [{"protocol": "TCP", "port": n} for n in (11105, 12105)])
                self.assertEqual(grpc["ports"], [{"protocol": "TCP", "port": 10105}])
                source, = grpc["from"]
                self.assertEqual(source["namespaceSelector"], {"matchLabels": {"kubernetes.io/metadata.name": "test-shared"}})
                expr, = source["podSelector"]["matchExpressions"]
                self.assertEqual((expr["key"], expr["operator"]), ("app.kubernetes.io/name", "In"))
                expected = set()
                for service in callers - {"project"}:
                    name = "shared-" + service
                    labels = docs["Deployment", name]["spec"]["template"]["metadata"]["labels"]
                    expected.add(labels[expr["key"]])
                    client = yaml.safe_load(docs["ConfigMap", name + "-config"]["data"]["config.yaml"])
                    self.assertEqual(client["services"]["shared-ai"], "shared-ai.test-shared.svc.cluster.local:10105")
                self.assertCountEqual(expr["values"], expected)
                app, = pod["spec"]["containers"]
                for probe in ("startupProbe", "readinessProbe"):
                    self.assertEqual(app[probe]["tcpSocket"], {"port": "grpc"})
                cfg = yaml.safe_load(docs["ConfigMap", "shared-ai-config"]["data"]["config.yaml"])
                self.assertEqual(cfg["metrics"]["endpoint"], "lgtm-otlp.observability.svc:4317")
                self.assertEqual(cfg["extra"]["runFieldKeyFile"], "/run/service-secret/run-fields.json")
                self.assertEqual(cfg["extra"]["runBudget"]["maxMicros"], 0)
                self.assertEqual(cfg["extra"]["projectServer"]["addr"], "0.0.0.0:15105")
                self.assertNotIn("mtls", cfg["server"].get("grpc", {}))
                reverse = docs["NetworkPolicy", "shared-project-ingress"]["spec"]["ingress"]
                self.assertEqual(reverse[0]["from"], http["from"])
                for src, dst, port, rule, field in (
                    ("shared-project", "shared-ai", 15105, project, "aiTLS"),
                    ("shared-ai", "shared-project", 10115, reverse[1], "projectTLS"),
                ):
                    source = docs["Deployment", src]["spec"]["template"]["metadata"]["labels"]
                    self.assertEqual(rule["from"], [{"podSelector": {"matchLabels": source}}])
                    self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": port}])
                    self.assertIn(port, [p["port"] for p in docs["Service", dst]["spec"]["ports"]])
                    client = yaml.safe_load(docs["ConfigMap", src + "-config"]["data"]["config.yaml"])
                    self.assertEqual(client["services"][dst], f"{dst}.test-shared.svc.cluster.local:{port}")
                    self.assertEqual(client["extra"][field]["serverName"], dst)
                    self.assertEqual(client["extra"][field]["caFile"], "/run/service-secret/project-ai-ca.crt")
                    server = yaml.safe_load(docs["ConfigMap", dst + "-config"]["data"]["config.yaml"])
                    listener = server["extra"]["projectServer"] if dst == "shared-ai" else server["server"]["grpc"]
                    self.assertEqual(listener["mtls"]["clientCAFile"], "/run/service-secret/project-ai-ca.crt")
        for invalid in ({"namespace": ""}, {"podLabels": {}}):
            values["gateway"] = {"managed": False, **invalid}
            result = subprocess.run(args, input=json.dumps(values), text=True, capture_output=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("gateway.", result.stderr)

    def test_project_ai_opt_out_preserves_only_regular_ai_clients(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.ai.enabled=true,services.ai.image=example:test,redis.address=redis:6379",
            "--set", "services.project.enabled=true,services.project.image=example:test",
            "--set-string", "services.project.config.services.shared-ai=",
        ], text=True)
        docs = {(o["kind"], o["metadata"]["name"]): o for o in yaml.safe_load_all(rendered) if o}
        project = yaml.safe_load(docs["ConfigMap", "shared-project-config"]["data"]["config.yaml"])
        ai = yaml.safe_load(docs["ConfigMap", "shared-ai-config"]["data"]["config.yaml"])
        self.assertNotIn("shared-project", ai["services"])
        self.assertFalse(project["services"].get("shared-ai"))
        self.assertNotIn("aiTLS", project.get("extra", {}))
        self.assertNotIn("projectTLS", ai["extra"])
        self.assertNotIn("projectServer", ai["extra"])
        self.assertNotIn(("NetworkPolicy", "shared-project-ingress"), docs)
        self.assertCountEqual([p["port"] for p in docs["Service", "shared-ai"]["spec"]["ports"]],
                              [10105, 11105, 12105])

    def test_ai_cover_upload_uses_only_employee_gateway(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.ai.enabled=true,services.ai.image=shared-ai:test,redis.address=redis:6379",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        routes = next(doc for doc in yaml.safe_load_all(rendered)
                      if doc and doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == "shared-routes")
        rules = {rule["id"]: rule for rule in json.loads(routes["data"]["apply.json"])["rules"]}
        for role in ("manage", "portal"):
            rule = rules["shared-ai-" + role]
            self.assertTrue(rule["enabled"])
            route = rule["value"]
            uploads = [path for path in route["uris"] if path.endswith("/uploadCredential")]
            self.assertEqual(uploads, ["/api/shared/ai/manage/uploadCredential"] if role == "manage" else [])
            self.assertEqual(route["hosts"], [role + ".test"])
        employee = rules["shared-ai-manage"]["value"]
        self.assertEqual(employee["upstream"]["nodes"][0]["port"], 11105)
        self.assertNotIn("regex_uri", employee["plugins"]["proxy-rewrite"])
        trial = rules["shared-ai-trial-start"]["value"]
        self.assertCountEqual(trial["uris"], [f"/api/shared/ai/manage/run/{mode}/start" for mode in ("grounded", "agent")])
        self.assertFalse(set(trial["uris"]).intersection(employee["uris"]))
        self.assertEqual(trial["methods"], ["POST"])
        self.assertEqual(trial["hosts"], employee["hosts"])
        self.assertEqual(trial["plugins"], employee["plugins"])
        self.assertEqual(trial["upstream"]["nodes"], employee["upstream"]["nodes"])
        self.assertEqual(trial["upstream"]["retries"], 0)
        self.assertEqual(trial["upstream"]["timeout"]["read"], 120)
        remove = {rule["id"]: rule for rule in json.loads(routes["data"]["remove.json"])["rules"]}
        self.assertFalse(remove["shared-ai-trial-start"]["enabled"])

    def test_ai_trial_gateway_is_removed_when_management_is_disabled(self):
        for extra in ("services.ai.enabled=false", "services.ai.routes.manage=false", "gateway.manageHost="):
            with self.subTest(extra=extra):
                rendered = subprocess.check_output([
                    "helm", "template", "shared", str(CHART), "-n", "dev-shared",
                    "--set", "services.ai.enabled=true,services.ai.image=shared-ai:test,redis.address=redis:6379",
                    "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test", "--set", extra,
                ], text=True)
                routes = next(doc for doc in yaml.safe_load_all(rendered)
                              if doc and doc["kind"] == "ConfigMap" and doc["metadata"]["name"] == "shared-routes")
                for plan in ("apply.json", "remove.json"):
                    rules = {rule["id"]: rule for rule in json.loads(routes["data"][plan])["rules"]}
                    self.assertFalse(rules["shared-ai-trial-start"]["enabled"])
                    self.assertFalse(rules["shared-ai-manage"]["enabled"])

    def test_independent_subscription_client_credentials(self):
        args = ["helm", "template", "shared", str(CHART), "-n", "dev-shared",
                "--set", "gateway.managed=false,redis.address=redis:6379"]
        for service in ("catalog", "trade", "fulfillment"):
            args += ["--set", f"services.{service}.enabled=true,services.{service}.image=test"]
        default = subprocess.check_output(args, text=True)
        self.assertNotIn("base-subscription-commerce", default)
        self.assertNotIn("commerce.crt", default)
        active = subprocess.check_output([*args, "--set", "subscriptionPurchase.enabled=true"], text=True)
        docs = {o["metadata"]["name"]: o for o in yaml.safe_load_all(active) if o and o["kind"] == "ConfigMap"}
        for name in ("catalog", "trade", "fulfillment"):
            cfg = yaml.safe_load(docs[f"shared-{name}-config"]["data"]["config.yaml"])
            self.assertTrue(cfg["extra"]["subscriptionPurchase"])
            self.assertEqual(cfg["extra"]["subscriptionTLS"]["certFile"], "/run/service-secret/commerce.crt")
            self.assertEqual(cfg["services"]["base-subscription-commerce"], "base-subscription.dev-base.svc.cluster.local:13011")
            if name in ("catalog", "fulfillment"):
                self.assertEqual(cfg["server"]["grpc"]["mtls"]["certFile"], "/run/service-secret/service.crt")
            if name != "fulfillment":
                self.assertEqual(cfg["services"]["base-subscription"], "base-subscription.dev-base.svc.cluster.local:10011")

    def test_resource_requests(self):
        args = ["helm", "template", "shared", str(CHART), "-n", "dev-shared",
                "--set", "gateway.managed=false,redis.address=redis:6379",
                "--set", "services.member.enabled=true,services.comment.enabled=true"]

        def resources(*overrides):
            rendered = subprocess.check_output([*args, *overrides], text=True)
            return {doc["metadata"]["name"]: doc["spec"]["template"]["spec"]["containers"][0]["resources"]
                    for doc in yaml.safe_load_all(rendered) if doc and doc["kind"] == "Deployment"}

        self.assertEqual(resources()["shared-member"], {
            "requests": {"cpu": "25m", "memory": "64Mi", "ephemeral-storage": "64Mi"},
            "limits": {"ephemeral-storage": "1Gi"},
        })
        actual = resources("--set", "resources.requests.memory=96Mi,resources.limits.cpu=1,resources.limits.memory=256Mi",
                           "--set", "services.comment.resources.requests.cpu=50m,services.comment.resources.limits.cpu=2",
                           "--set", "resources.limits.ephemeral-storage=2Gi,services.comment.resources.limits.ephemeral-storage=3Gi")
        for name, cpu, limit in (("shared-comment", "50m", "3Gi"), ("shared-member", "25m", "2Gi")):
            self.assertEqual(actual[name], {
                "requests": {"cpu": cpu, "memory": "96Mi", "ephemeral-storage": "64Mi"},
                "limits": {"ephemeral-storage": limit},
            })

    def test_resource_zip_work_disk(self):
        for tmp, limit, extra in (("4Gi", "5Gi", []), ("8Gi", "10Gi", [
                "--set", "services.resource.tmpSizeLimit=8Gi,services.resource.resources.limits.ephemeral-storage=10Gi"])):
            result = subprocess.check_output([
                "helm", "template", "shared", str(CHART), "-n", "dev-shared",
                "--set", "services.resource.enabled=true,redis.address=redis:6379,gateway.managed=false", *extra,
            ], text=True)
            pod = next(o["spec"]["template"]["spec"] for o in yaml.safe_load_all(result) if o and o["kind"] == "Deployment")
            app = pod["containers"][0]
            self.assertEqual(app["resources"]["requests"]["ephemeral-storage"], "256Mi")
            self.assertEqual(app["resources"]["limits"], {"ephemeral-storage": limit})
            self.assertIn({"name": "work-tmp", "emptyDir": {"sizeLimit": tmp}}, pod["volumes"])
            self.assertIn({"name": "work-tmp", "mountPath": "/tmp"}, app["volumeMounts"])

    def test_tenant_validity_injection(self):
        catalog = yaml.safe_load((CHART / "catalog.yaml").read_text())
        defaults = ["helm", "template", "shared", str(CHART), "-n", "dev-shared"]
        args = [*defaults, "--set", "gateway.managed=false,redis.address=redis:6379,baseNamespace=custom-base,clusterDomain=test.local"]
        args += ["--set", "services.cart.config.services.base-audit-accounts=accounts:10012"]
        args += ["--set", "services.promotion.config.services.base-audit-accounts=accounts:10012"]
        for name in catalog:
            args += ["--set", f"services.{name}.enabled=true,services.{name}.image=shared-{name}:test"]
        for overrides, project, target, validity in [
            ([], "oipivot-dev", "base-subscription.custom-base.svc.test.local:10011", {}),
            (["--set", "project=demo,subscriptionAddress=external:11011,tenantValidity.mode=header,tenantValidity.ttlSeconds=180"],
             "demo", "external:11011", {"mode": "header", "ttlSeconds": 180, "key": "file:///run/service-secret/verifier.pem"}),
            (["--set", "tenantValidity.disabled=true"], "oipivot-dev", None, {"disabled": True}),
        ]:
            with self.subTest(validity=validity):
                rendered = subprocess.check_output([*args, *overrides], text=True)
                configs = {doc["metadata"]["name"]: yaml.safe_load(doc["data"]["config.yaml"])
                           for doc in yaml.safe_load_all(rendered)
                           if doc and doc["kind"] == "ConfigMap" and "config.yaml" in doc["data"]}
                for name, spec in catalog.items():
                    cfg = configs["shared-" + name + "-config"]
                    self.assertEqual(cfg["project"], project)
                    self.assertEqual(cfg["services"].get("base-subscription"), target if spec.get("tenantValidity") else None)
                    self.assertEqual(cfg.get("tenantValidity", {}), validity if spec.get("tenantValidity") else {})
        for options, key in [(defaults, "tenantValidity.key"), (args, "services.member.config.tenantValidity.key")]:
            invalid = subprocess.run([*options, "--set", key + "=TEST-DO-NOT-EMIT"], text=True, capture_output=True)
            self.assertNotEqual(invalid.returncode, 0)
            self.assertIn("Secret", invalid.stderr)
            self.assertNotIn("TEST-DO-NOT-EMIT", invalid.stdout + invalid.stderr)

    def test_operations_service_addresses(self):
        for overrides, base in (([], "dev-base"), (["--set", "baseNamespace=directory"], "directory")):
            with self.subTest(base=base):
                rendered = subprocess.check_output([
                    "helm", "template", "shared", str(CHART), "-n", "dev-shared",
                    "--set", "services.operations.enabled=true",
                    "--set", "services.operations.image=shared-operations:test",
                    "--set", "gateway.managed=false", *overrides,
                ], text=True)
                config = next(doc for doc in yaml.safe_load_all(rendered)
                              if doc and doc["metadata"]["name"] == "shared-operations-config")
                parsed = yaml.safe_load(config["data"]["config.yaml"])
                self.assertTrue(parsed["data"]["noCreateSchema"])
                services = parsed["services"]
                self.assertEqual(services.get("base-tenant"), f"base-tenant.{base}.svc.cluster.local:10017")
                self.assertEqual(services.get("base-static"), f"base-static.{base}.svc.cluster.local:10004")
                self.assertEqual(services["shared-member"], "shared-member.dev-shared.svc.cluster.local:10114")
                self.assertEqual(services["shared-approval"], "shared-approval.dev-shared.svc.cluster.local:10106")
                self.assertEqual(services["shared-ai"], "shared-ai.dev-shared.svc.cluster.local:10105")

    def test_operations_restricts_both_gateways_to_public_http(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.operations.enabled=true,services.operations.image=shared-operations:test",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["ConfigMap", "shared-operations-config"]["data"]["config.yaml"])
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        ports = docs["Service", "shared-operations"]["spec"]["ports"]
        self.assertCountEqual([p["port"] for p in ports], [10103, 11103, 12103])
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        by_id = {rule["id"]: rule for rule in rules}
        root = CHART.parents[2]
        api = root / "backend/api/shared/operations/v1"
        menu = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        for rpc, action in (("ListEvaluationBindings", "read"), ("PreviewEvaluationBinding", "read"),
                            ("ReadEvaluationEffects", "read"), ("PreviewAIReview", "manage"),
                            ("EvaluateWithAI", "manage")):
            prefix = "/api.shared.operations.SharedOperationsManagePlus/" + rpc
            assignments = re.findall(r"\('([^']+)', '([^']+)', '" + re.escape(prefix) + "'", menu)
            self.assertEqual(assignments, [("shared-operations-admin", action)])
        paths = {path for src in api.glob("*service.proto") for path in
                 re.findall(r'(?:get|post|put|delete|patch)\s*:\s*"([^"]+)"', src.read_text())}
        for role, port, count in (("manage", 11103, 230), ("portal", 12103, 35)):
            route = by_id["shared-operations-" + role]["value"]
            prefix = "/api/shared/operations/" + role + "/"
            expected = {p for p in paths if p.startswith(prefix)} - {prefix + "health"}
            self.assertEqual(len(expected), count)
            self.assertCountEqual(route["uris"], expected)
            self.assertEqual(route["hosts"], [role + ".test"])
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])
            stripped = route["plugins"]["proxy-rewrite"]["headers"]["remove"]
            self.assertEqual("X-Md-Global-Identity" in stripped, role == "manage")
            if role == "portal":
                gateway = (root / "deploy/docker/member-web/nginx.conf.template").read_text()
                pattern = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^" + prefix in line)
                self.assertTrue(all(re.fullmatch(pattern, path) for path in expected))


    def test_fulfillment_private_grpc(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.fulfillment.enabled=true,services.fulfillment.image=shared-fulfillment:test",
            "--set", "services.fulfillment.config.services.shared-catalog=directory:10116",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=member.test",
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["ConfigMap", "shared-fulfillment-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["services"]["shared-catalog"], "directory:10116")
        self.assertEqual(cfg["services"]["base-audit"], "base-audit.dev-base.svc.cluster.local:10012")
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertNotIn("tenantValidity", cfg)
        self.assertEqual(cfg["server"]["grpc"]["mtls"], {
            "certFile": "/run/service-secret/service.crt", "keyFile": "/run/service-secret/service.key",
            "clientCAFile": "/run/service-secret/ca.crt",
        })
        pod = docs["Deployment", "shared-fulfillment"]["spec"]["template"]["spec"]
        self.assertIn({"name": "credentials", "secret": {"secretName": "shared-fulfillment-runtime"}}, pod["volumes"])
        app, = pod["containers"]
        self.assertIn({"name": "OIPIVOT_REQUIRE_GRPC_MTLS", "value": "true"}, app["env"])
        self.assertEqual({p["name"]: p["containerPort"] for p in app["ports"]}, {"grpc": 10118, "manage": 11118})
        self.assertEqual(app["readinessProbe"]["tcpSocket"]["port"], "grpc")
        self.assertCountEqual(docs["Service", "shared-fulfillment"]["spec"]["ports"],
                              [{"name": "grpc", "port": 10118, "targetPort": "grpc"},
                               {"name": "manage", "port": 11118, "targetPort": "manage"}])
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        self.assertEqual([r["id"] for r in rules if r["enabled"] and r["id"].startswith("shared-fulfillment")],
                         ["shared-fulfillment-manage"])
        base = yaml.safe_load((CHART.parent / "examples/fulfillment-base-values.yaml").read_text())
        audit, = base["services"]["audit"]["extraIngress"]
        caller, = audit["from"]
        self.assertEqual(caller["namespaceSelector"]["matchLabels"]["kubernetes.io/metadata.name"], "dev-shared")
        self.assertEqual(caller["podSelector"]["matchLabels"]["app.kubernetes.io/name"], "shared-fulfillment")
        self.assertEqual(audit["ports"], [{"protocol": "TCP", "port": 10012}])
        policy = yaml.safe_load((CHART.parent / "examples/fulfillment-ingress.yaml").read_text())
        self.assertEqual(policy["spec"]["podSelector"]["matchLabels"]["app.kubernetes.io/name"], "shared-fulfillment")
        rule, employee = policy["spec"]["ingress"]
        self.assertEqual(employee["from"], [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "gateway"}}}])
        self.assertEqual(employee["ports"], [{"protocol": "TCP", "port": 11118}])
        self.assertEqual(rule["from"], [{"podSelector": {"matchLabels": {"app.kubernetes.io/name": "shared-trade"}}}])
        self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": 10118}])

    def test_trade_public_operations_match_auth_and_routing(self):
        args = ["helm", "template", "shared", str(CHART), "-n", "dev-shared",
                "--set", "services.trade.enabled=true,services.trade.image=shared-trade:test,redis.address=redis:6379",
                "--set", "gateway.manageHost=manage.test,gateway.portalHost=member.test"]
        default = subprocess.check_output(args, text=True)
        routes = next(doc for doc in yaml.safe_load_all(default) if doc and doc["metadata"]["name"] == "shared-routes")
        self.assertEqual([r["id"] for r in json.loads(routes["data"]["apply.json"])["rules"] if r["enabled"]],
                         ["shared-trade-manage"])
        rejection = subprocess.run([*args, "--set-string", "services.trade.memberSite.tenantID=seller"],
                                   capture_output=True, text=True)
        self.assertNotEqual(rejection.returncode, 0)
        self.assertIn("services.trade.memberSite", rejection.stderr)
        site = "services.trade.memberSite.tenantID=seller,services.trade.memberSite.realm=default"
        missing = subprocess.run([*args, "--set-string", site], capture_output=True, text=True)
        self.assertNotEqual(missing.returncode, 0)
        self.assertIn("base-audit-accounts", missing.stderr)
        rendered = subprocess.check_output([*args, "--set-string", site,
            "--set-string", "services.trade.config.services.base-audit-accounts=accounts:10012"], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["ConfigMap", "shared-trade-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["services"]["base-audit-accounts"], "accounts:10012")
        self.assertEqual(cfg["extra"]["accountTLS"]["serverNames"], {"base-audit": "base-audit"})
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertEqual(cfg["workflow"]["namespace"], "dev-shared")
        self.assertTrue(cfg["data"]["redis"]["addr"])
        self.assertTrue(cfg["data"]["cache"]["prefix"].startswith("dev-shared:shared-trade:"))
        self.assertEqual(cfg["services"]["base-payment"], "base-payment.dev-base.svc.cluster.local:10023")
        for name, port in (("catalog", 10116), ("member", 10114), ("fulfillment", 10118)):
            self.assertEqual(cfg["services"]["shared-" + name], f"shared-{name}.dev-shared.svc.cluster.local:{port}")
        base = yaml.safe_load((CHART.parent / "examples/trade-base-values.yaml").read_text())
        for service, config in base["services"].items():
            rule, = config["extraIngress"]
            self.assertEqual(rule["from"][0]["podSelector"]["matchLabels"]["app.kubernetes.io/name"], "shared-trade")
            self.assertTrue(cfg["services"]["base-" + service].endswith(":" + str(rule["ports"][0]["port"])))
        policy = yaml.safe_load((CHART.parent / "examples/trade-ingress.yaml").read_text())
        http, = policy["spec"]["ingress"]
        self.assertCountEqual([p["port"] for p in http["ports"]], [11117, 12117])
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        active = {r["id"]: r["value"] for r in rules if r["enabled"]}
        self.assertEqual(set(active), {"shared-trade-manage", "shared-trade-portal"})
        root = CHART.parents[2]
        for role, suffix, host, port, count in (("manage", "", "manage.test", 11117, 74),
                                                 ("portal", "_portal", "member.test", 12117, 16)):
            route = active["shared-trade-" + role]
            self.assertEqual(route["methods"], ["POST"])
            self.assertEqual(route["hosts"], [host])
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            proto = (root / f"backend/api/shared/trade/v1/plus{suffix}_service.proto").read_text()
            paths = re.findall(r'post\s*:\s*"([^"]+)"', proto)
            self.assertEqual(len(paths), count)
            self.assertCountEqual(route["uris"], paths)
            headers = route["plugins"]["proxy-rewrite"]["headers"]
            self.assertIn("X-Md-Global-Service-Id", headers["remove"])
            if role == "manage":
                self.assertNotIn("set", headers)
                policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
                assigned = re.findall(r"'/api\.shared\.trade\.SharedTradeManagePlus/(\w+)'", policies)
                internal = re.findall(r"rpc (\w+)\([^)]+\)\s+returns\s+\([^)]+\)\s*;", proto)
                self.assertCountEqual(internal, [
                    "PreviewReturn", "ResolveReturnScope", "HoldReturn", "ReleaseReturn",
                    "GetReturnProgress", "ListReturnChanges", "AuthorizeReverse", "ApproveReturn",
                    "PreviewInvoice", "HoldInvoice", "GetInvoiceHold", "BeginInvoiceIssue",
                    "CommitInvoice", "ReleaseInvoice", "ListInvoiceAdjustments",
                    "BeginInvoiceAdjustment", "AcknowledgeInvoiceAdjustment", "ListFinancialFacts",
                ])
                self.assertFalse(set(internal).intersection(assigned))
                self.assertCountEqual(assigned + internal, re.findall(r"rpc (\w+)\(", proto))
                files = ["tenant-web/nginx.conf.template", "tenant-web/site.local.conf"]
            else:
                self.assertEqual(headers["set"], {"X-Md-Global-Tenantid": "seller", "X-Md-Global-Realm": "default"})
                self.assertNotIn("X-Md-Global-Identity", headers["remove"])
                files = ["member-web/nginx.conf.template"]
            for filename in files:
                gateway = (root / "deploy/docker" / filename).read_text()
                prefix = "/api/shared/trade/" + role + "/"
                regex = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^" + prefix in line)
                self.assertIn("limit_except POST { deny all; }", gateway.split(regex)[1].split("set $")[0])
                for path in paths:
                    restricted = filename.endswith("site.local.conf") and any(
                        segment in path for segment in ("/finance/payouts/", "/finance/refund/owner/", "/finance/differences/"))
                    self.assertEqual(bool(re.fullmatch(regex, path)), not restricted, path)
                self.assertIsNone(re.fullmatch(regex, prefix + "health"))
                if role == "portal":
                    self.assertIsNone(re.fullmatch(regex, prefix + "seller/gate/detail"))
                    self.assertIsNone(re.fullmatch(regex, prefix + "buyer/order/list"))
                elif filename.endswith(".template"):
                    for key in ("tenantid", "realm"):
                        self.assertTrue(any(re.match(line.split()[0][1:], paths[0]) for line in gateway.splitlines()
                                            if line.strip().startswith("~^/api/shared/") and
                                            line.endswith(" $http_x_md_global_" + key + ";")))

    def test_inventory_is_employee_only(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.catalog.enabled=true,services.catalog.image=shared-catalog:test",
            "--set", "services.inventory.enabled=true,services.inventory.image=shared-inventory:test",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=member.test",
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        active = {r["id"]: r["value"] for r in rules if r["enabled"] and r["id"].startswith("shared-inventory")}
        self.assertEqual(set(active), {"shared-inventory-manage"})
        route = active["shared-inventory-manage"]
        self.assertEqual(route["methods"], ["POST"])
        self.assertEqual(route["hosts"], ["manage.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 11119)
        for key in ("Staff-Id", "Service-Id", "Identity"):
            self.assertIn("X-Md-Global-" + key, route["plugins"]["proxy-rewrite"]["headers"]["remove"])
        root = CHART.parents[2]
        proto = (root / "backend/api/shared/inventory/v1/plus_service.proto").read_text()
        paths = re.findall(r'post\s*:\s*"([^"]+)"', proto)
        self.assertEqual(len(paths), 35)
        self.assertCountEqual(route["uris"], paths)
        menus = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        assigned = re.findall(r"'/api\.shared\.inventory\.SharedInventoryManagePlus/(\w+)'", menus)
        operations = re.findall(r"rpc (\w+)\(", proto)
        internal = {"GetAvailability", "Reserve", "GetReservation", "Commit", "Release",
                    "Ship", "CloseShipment", "GetMovement", "ReceiveReturn"}
        self.assertCountEqual(operations, [*assigned, *internal])
        self.assertTrue(internal.isdisjoint(assigned))
        self.assertNotIn("shared-inventory", (CHART.parent / "web/staff-http.yaml").read_text())
        for filename in ("nginx.conf.template", "site.local.conf"):
            gateway = (root / "deploy/docker/tenant-web" / filename).read_text()
            prefix = "/api/shared/inventory/manage/"
            pattern = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^" + prefix in line)
            self.assertIn("limit_except POST { deny all; }", gateway.split(pattern)[1].split("set $service")[0])
            self.assertTrue(all(re.fullmatch(pattern, path) for path in paths))
            for action in ("health", "grant/delete", "item/create", "supply/delete", "balance/save", "movement/delete", "receipt/delete",
                           "adjustment/save", "adjustment/delete", "reservation/release", "reservation/get",
                           "return/receive", "return/save", "return/delete", "getAvailability", "reserve", "getReservation", "commit",
                           "release", "ship", "closeShipment", "getMovement", "receiveReturn"):
                self.assertIsNone(re.fullmatch(pattern, prefix + action))
            if filename.endswith(".template"):
                for field in ("tenantid", "realm"):
                    self.assertTrue(any(re.match(line.split()[0][1:], paths[0]) for line in gateway.splitlines()
                                        if line.strip().startswith("~^/api/shared/") and
                                        line.endswith(" $http_x_md_global_" + field + ";")))
        self.assertNotIn("shared-inventory", (root / "deploy/docker/member-web/nginx.conf.template").read_text())

    def test_catalog_audience_routes_and_internal_pricing(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.catalog.enabled=true,services.catalog.image=shared-catalog:test",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=member.test",
            "--set-string", "services.catalog.memberSite.tenantID=seller,services.catalog.memberSite.realm=default",
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["ConfigMap", "shared-catalog-config"]["data"]["config.yaml"])
        expected = {"base-iam": 10006, "base-audit": 10012, "base-tenant": 10017}
        addresses = {name: f"{name}.dev-base.svc.cluster.local:{port}" for name, port in expected.items()}
        # 存储服务由 Base 清单按调用方放行，不重复写入人工 extraIngress。
        addresses["base-static"] = "base-static.dev-base.svc.cluster.local:10004"
        storage = yaml.safe_load((CHART.parent / "base/catalog.yaml").read_text())["static"]
        self.assertIn("shared-catalog", storage["storageClients"])
        self.assertEqual(cfg["data"]["objectStore"], {
            "mode": "static", "service": "shared-catalog",
            "s3Presign": {"confirmTemporary": True, "matchPrefixes": ["static://managed/shared-catalog"]},
        })
        addresses["shared-member"] = "shared-member.dev-shared.svc.cluster.local:10114"
        addresses["base-subscription"] = "base-subscription.dev-base.svc.cluster.local:10011"
        self.assertEqual(cfg["services"], addresses)
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        self.assertTrue(cfg["data"]["noCreateSchema"])
        base = yaml.safe_load((CHART.parent / "examples/catalog-base-values.yaml").read_text())
        self.assertEqual(set(base["services"]), {key.removeprefix("base-") for key in expected})
        for service, config in base["services"].items():
            rule, = config["extraIngress"]
            self.assertEqual(rule["ports"], [{"protocol": "TCP", "port": expected["base-" + service]}])
            self.assertEqual(rule["from"], [{
                "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "dev-shared"}},
                "podSelector": {"matchLabels": {"app.kubernetes.io/name": "shared-catalog"}},
            }])
        policy = yaml.safe_load((CHART.parent / "examples/catalog-ingress.yaml").read_text())
        http, grpc = policy["spec"]["ingress"]
        self.assertCountEqual([p["port"] for p in http["ports"]], [11116, 12116])
        self.assertEqual(grpc["ports"], [{"protocol": "TCP", "port": 10116}])
        self.assertCountEqual(grpc["from"], [{"podSelector": {"matchLabels": {"app.kubernetes.io/name": peer}}}
                                             for peer in ("shared-trade",)])
        ports = docs["Service", "shared-catalog"]["spec"]["ports"]
        self.assertCountEqual([p["port"] for p in ports], [10116, 11116, 12116])
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        active = {r["id"]: r["value"] for r in rules if r["enabled"]}
        self.assertEqual(set(active), {"shared-catalog-manage", "shared-catalog-portal"})
        for route in active.values():
            self.assertEqual(route["methods"], ["POST"])
        route = active["shared-catalog-manage"]
        self.assertEqual(route["hosts"], ["manage.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 11116)
        self.assertIn("X-Md-Global-Service-Id", route["plugins"]["proxy-rewrite"]["headers"]["remove"])
        self.assertNotIn("set", route["plugins"]["proxy-rewrite"]["headers"])
        root = CHART.parents[2]
        proto = (root / "backend/api/shared/catalog/v1/plus_service.proto").read_text()
        paths = re.findall(r'post\s*:\s*"([^"]+)"', proto)
        self.assertEqual(len(paths), 43)
        self.assertCountEqual(route["uris"], paths)
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        assigned = re.findall(r"'/api\.shared\.catalog\.SharedCatalogManagePlus/(\w+)'", policies)
        actions = re.findall(r"rpc (\w+)\([^\n]+\{", proto)
        self.assertEqual(len(actions), len(paths))
        # 图片上传按资源分别核验普通商品或订阅草稿权限，不能另授通用上传权。
        self.assertIn("UploadCredential", actions)
        self.assertIn("SaveProductDraft", assigned)
        self.assertIn("SaveSubscriptionDraft", assigned)
        self.assertCountEqual(assigned, [action for action in actions if action != "UploadCredential"])
        for filename in ("nginx.conf.template", "site.local.conf"):
            gateway = (root / "deploy/docker/tenant-web" / filename).read_text()
            prefix = "/api/shared/catalog/manage/"
            pattern = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^" + prefix in line)
            self.assertIn("limit_except POST { deny all; }", gateway.split(pattern)[1].split("set $service")[0])
            self.assertTrue(all(re.fullmatch(pattern, path) for path in paths))
            for action in ("health", "resolveOffers", "listTradeShopGrants", "checkShopFinance", "resolveCollectionSeller",
                           "resolveSubscriptionOffer", "listVisibleSubscriptionOffers", "listing/add",
                           "shop/delete", "shop/product/delete", "location/delete", "sellerParty/approve"):
                self.assertIsNone(re.fullmatch(pattern, prefix + action))

        route = active["shared-catalog-portal"]
        self.assertEqual(route["hosts"], ["member.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 12116)
        self.assertNotIn("X-Md-Global-Identity", route["plugins"]["proxy-rewrite"]["headers"]["remove"])
        self.assertEqual(route["plugins"]["proxy-rewrite"]["headers"]["set"], {
            "X-Md-Global-Tenantid": "seller", "X-Md-Global-Realm": "default",
        })
        proto = (root / "backend/api/shared/catalog/v1/plus_portal_service.proto").read_text()
        paths = re.findall(r'post\s*:\s*"([^"]+)"', proto)
        self.assertEqual(len(paths), 3)
        self.assertCountEqual(route["uris"], paths)
        gateway = (root / "deploy/docker/member-web/nginx.conf.template").read_text()
        pattern = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^/api/shared/catalog/" in line)
        self.assertIn("limit_except POST { deny all; }", gateway.split(pattern)[1].split("set $catalog")[0])
        self.assertTrue(all(re.fullmatch(pattern, path) for path in paths))
        self.assertIsNone(re.fullmatch(pattern, "/api/shared/catalog/manage/listing/accessible/list"))

    def test_catalog_member_route_requires_fixed_site(self):
        args = [
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.catalog.enabled=true,services.catalog.image=shared-catalog:test",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=member.test",
        ]
        rendered = subprocess.check_output(args, text=True)
        config = next(doc for doc in yaml.safe_load_all(rendered) if doc and doc["metadata"]["name"] == "shared-routes")
        active = [rule["id"] for rule in json.loads(config["data"]["apply.json"])["rules"] if rule["enabled"]]
        self.assertEqual(active, ["shared-catalog-manage"])
        for invalid in (
            "services.catalog.memberSite.tenantID=seller",
            "services.catalog.memberSite.tenantID=$host,services.catalog.memberSite.realm=default",
            "services.catalog.memberSite.tenantID=seller,services.catalog.memberSite.realm=default,gateway.portalHost=*.test",
        ):
            with self.subTest(invalid=invalid):
                result = subprocess.run([*args, "--set-string", invalid], capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("services.catalog.memberSite", result.stderr)

    def test_calendar_staff_and_member_routes(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "-f", str(CHART.parent / "examples/calendar-shared-values.yaml"),
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        member = yaml.safe_load(docs["ConfigMap", "shared-member-config"]["data"]["config.yaml"])["extra"]
        self.assertEqual(member["allowedMemberValidationCallers"], ["shared-calendar"])
        for permission in ("allowedMemberIDCallers", "allowedUnmaskCallers"):
            self.assertNotIn("shared-calendar", member.get(permission, []))
        config = yaml.safe_load(docs["ConfigMap", "shared-calendar-config"]["data"]["config.yaml"])
        self.assertEqual(config["manageAuth"], {"type": "iam", "addr": "base-iam.dev-base.svc.cluster.local:10006"})
        self.assertNotIn("portalAuth", config)
        self.assertEqual(config["services"]["shared-member"], "shared-member.dev-shared.svc.cluster.local:10114")
        self.assertEqual(config["services"]["base-tenant"], "base-tenant.dev-base.svc.cluster.local:10017")
        ports = docs["Service", "shared-calendar"]["spec"]["ports"]
        self.assertEqual({p["name"]: p["port"] for p in ports}, {"grpc": 10109, "manage": 11109, "portal": 12109})
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        active = {r["id"]: r["value"] for r in rules if r["enabled"] and r["id"].startswith("shared-calendar-")}
        self.assertEqual(set(active), {"shared-calendar-manage", "shared-calendar-portal"})
        root = CHART.parents[2]
        api = root / "backend/api/shared/calendar/v1"
        for role, host, port in (("manage", "staff", 11109), ("portal", "member", 12109)):
            route = active["shared-calendar-" + role]
            prefix = f"/api/shared/calendar/{role}/"
            paths = [path for file in api.glob("*service.proto") for path in
                     re.findall(r'post\s*:\s*"([^"]+)"', file.read_text()) if path.startswith(prefix)]
            self.assertIn(prefix + "my/occurrences", paths)
            self.assertCountEqual(route["uris"], paths)
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            self.assertEqual(route["hosts"], [host + ".dev.example.com"])
            rewrite = route["plugins"]["proxy-rewrite"]
            self.assertNotIn("regex_uri", rewrite)
            self.assertEqual("X-Md-Global-Identity" in rewrite["headers"]["remove"], role == "manage")
            if role == "portal":
                self.assertTrue(all(path.startswith(prefix + "my/") for path in paths))
                self.assertIn(prefix + "my/invitee/lookup", paths)
                self.assertFalse(any(path.endswith("/attachments") for path in paths))
        example = yaml.safe_load((root / "backend/shared/calendar/configs/examples/iam-rbac.yaml.example").read_text())
        self.assertEqual(example["extra"]["default_staff_roles"], ["r:calendar-personal-read", "r:calendar-personal-write"])
        rbac = example["extra"]["syncRBAC"]
        policies = {p["name"]: p for p in rbac["policies"]["data"]}
        actions = {r["v2"]: r["v0"] for r in rbac["casbinRules"]["data"]}
        self.assertCountEqual(actions, [o["name"] for o in rbac["operations"]["data"]])
        for operation, policy in actions.items():
            self.assertTrue(operation.startswith("/api.shared.calendar.SharedCalendarManagePlus/"))
            self.assertIn(policy.removeprefix("p:"), policies)
        self.assertIn("p:personal-calendar-write", actions.values())
        self.assertNotIn("p:personal-calendar-write", [
            p for op, p in actions.items() if op.endswith(("/PublishAllEventDrafts", "/RestoreEvent", "/CancelEvent"))
        ])

    def test_project_contracts_match_public_listeners_and_iam(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "-f", str(CHART.parent / "examples/project-shared-values.yaml"),
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        settings = yaml.safe_load(docs["ConfigMap", "shared-project-config"]["data"]["config.yaml"])
        self.assertTrue(settings["data"]["noCreateSchema"])
        self.assertEqual(settings["manageAuth"]["addr"], "base-iam.dev-base.svc.cluster.local:10006")
        self.assertEqual(settings["services"]["shared-member"], "shared-member.dev-shared.svc.cluster.local:10114")
        self.assertEqual(settings["services"]["shared-task"], "shared-task.dev-shared.svc.cluster.local:10107")
        self.assertNotIn("processOwner", settings.get("extra", {}))
        self.assertNotIn("shared-ai", settings["services"])
        self.assertNotIn("aiTLS", settings.get("extra", {}))
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        active = {r["id"]: r["value"] for r in rules if r["enabled"]}
        self.assertEqual(set(active), {"shared-project-manage", "shared-project-portal"})
        root = CHART.parents[2]
        api = root / "backend/api/shared/project/v1"
        for role, host, port in (("manage", "staff", 11115), ("portal", "member", 12115)):
            prefix = f"/api/shared/project/{role}/project/"
            route = active["shared-project-" + role]
            paths = [path for file in api.glob("*service.proto") for path in
                     re.findall(r'post\s*:\s*"([^"]+)"', file.read_text()) if path.startswith(prefix)]
            self.assertTrue(paths)
            self.assertCountEqual(route["uris"], paths)
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            self.assertEqual(route["hosts"], [host + ".dev.example.com"])
            stripped = route["plugins"]["proxy-rewrite"]["headers"]["remove"]
            self.assertEqual("X-Md-Global-Identity" in stripped, role == "manage")
            if role == "portal":
                gateway = (root / "deploy/docker/member-web/nginx.conf.template").read_text()
                pattern = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^" + prefix in line)
                self.assertTrue(all(re.fullmatch(pattern, path) for path in paths))
                for action in ("readTenantSetting", "readAnswerEffects", "readProgressEffects", "updateTenantSetting", "listGovernance", "appointReplacement"):
                    self.assertIsNone(re.fullmatch(pattern, prefix + action))
        manage = (api / "plus_service.proto").read_text()
        protected = {rpc for note, rpc in re.findall(r"// (.+)\n\s+rpc (\w+)\(", manage) if "[免权限]" not in note}
        # 原单核验只接受 AI 服务的双向认证身份。不可声明 HTTP 路由或授予员工菜单权限。
        internal = set(re.findall(r"^  rpc (\w+)\(\w+\) returns \(\w+\);$", manage, re.MULTILINE))
        self.assertEqual(internal, {"GetAgentRunOutcome"})
        self.assertIn("CreateJointProject", protected)
        policies = (root / "deploy/docker/tenant-web/menus.sql").read_text()
        assigned = set(re.findall(r"'/api.shared.project.SharedProjectManagePlus/(\w+)'", policies))
        self.assertSetEqual(assigned, (protected - internal) | {"ListMyProjects"})

    def test_assessment_restricts_both_gateways_to_public_http(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.assessment.enabled=true,services.assessment.image=shared-assessment:test",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["ConfigMap", "shared-assessment-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["services"]["shared-ai"], "shared-ai.dev-shared.svc.cluster.local:10105")
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertEqual(cfg["extra"]["fieldKeyFile"], "/run/service-secret/fields.json")
        ports = docs["Service", "shared-assessment"]["spec"]["ports"]
        self.assertCountEqual([p["port"] for p in ports], [10209, 11209, 12209])
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        by_id = {rule["id"]: rule for rule in rules}
        api = CHART.parents[2] / "backend/api/shared/assessment/v1"
        menu = (CHART.parents[2] / "deploy/docker/tenant-web/menus.sql").read_text()
        action = "/api.shared.assessment.SharedAssessmentManagePlus/ReadGradingEffects"
        assignments = re.findall(r"\('([^']+)', '([^']+)', '" + re.escape(action) + "'", menu)
        self.assertEqual(assignments, [("shared-assessment", "read")])
        paths = {path for src in api.glob("*service.proto") for path in
                 re.findall(r'(?:get|post|put|delete|patch)\s*:\s*"([^"]+)"', src.read_text())}
        for role, port, count in (("manage", 11209, 92), ("portal", 12209, 16)):
            route = by_id["shared-assessment-" + role]["value"]
            prefix = "/api/shared/assessment/" + role + "/"
            expected = {p for p in paths if p.startswith(prefix)} - {prefix + "health"}
            self.assertEqual(len(expected), count)
            self.assertCountEqual(route["uris"], expected)
            self.assertEqual(route["hosts"], [role + ".test"])
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])

    def test_elearning_separates_employee_and_member(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.elearning.enabled=true",
            "--set", "services.elearning.config.extra.ownerService=test-bff",
            "--set", "gateway.managed=false",
        ], text=True)
        docs = {d["metadata"]["name"]: d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["shared-elearning-config"]["data"]["config.yaml"])
        self.assertEqual(cfg["extra"]["ownerService"], "test-bff")
        self.assertEqual(cfg["services"]["base-tenant"], "base-tenant.dev-base.svc.cluster.local:10017")
        service = next(doc for doc in yaml.safe_load_all(rendered) if doc and doc["kind"] == "Service")
        self.assertCountEqual([p["port"] for p in service["spec"]["ports"]], [10206, 11206, 12206])
        self.assertNotIn("base-im", cfg["services"])
        self.assertIn("shared-member", cfg["services"])
        self.assertEqual(cfg["manageAuth"]["type"], "iam")

    def test_studio_separates_employee_and_member(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.studio.enabled=true",
            "--set", "gateway.managed=false",
        ], text=True)
        docs = {d["metadata"]["name"]: d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["shared-studio-config"]["data"]["config.yaml"])
        self.assertNotIn("approvalOwner", cfg.get("extra", {}))
        self.assertIn("shared-approval", cfg["services"])
        self.assertEqual(cfg["services"]["base-tenant"], "base-tenant.dev-base.svc.cluster.local:10017")
        service = next(doc for doc in yaml.safe_load_all(rendered) if doc and doc["kind"] == "Service")
        self.assertCountEqual([p["port"] for p in service["spec"]["ports"]], [10208, 11208, 12208])
        self.assertNotIn("base-im", cfg["services"])
        self.assertIn("shared-member", cfg["services"])
        self.assertEqual(cfg["manageAuth"]["type"], "iam")

    def test_content_tenant_routes(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.content.enabled=true",
            "--set", "services.content.image=shared-content:test",
            "--set", "redis.address=redis:6379",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        configs = {doc["metadata"]["name"]: doc["data"] for doc in yaml.safe_load_all(rendered)
                   if doc and doc["kind"] == "ConfigMap"}
        config = yaml.safe_load(configs["shared-content-config"]["config.yaml"])
        self.assertEqual(config["manageAuth"], {"type": "iam", "addr": config["services"]["base-iam"]})
        self.assertNotIn("portalAuth", config)
        rules = {rule["id"]: rule for rule in json.loads(configs["shared-routes"]["apply.json"])["rules"]}
        for role, port in (("manage", 11102), ("portal", 12102)):
            with self.subTest(role=role):
                rule = rules["shared-content-" + role]
                self.assertTrue(rule["enabled"])
                self.assertEqual(rule["parameters"]["port"], port)
                self.assertEqual(rule["parameters"]["hosts"], [role + ".test"])
                self.assertEqual(rule["parameters"]["uri"], "/api/shared/content/" + role + "/*")
                self.assertNotIn("regex_uri", rule["value"]["plugins"]["proxy-rewrite"])


    def test_facility_employee_listeners(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.facility.enabled=true,redis.address=redis:6379",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        configs = {doc["metadata"]["name"]: doc["data"] for doc in yaml.safe_load_all(rendered)
                   if doc and doc["kind"] == "ConfigMap"}
        config = yaml.safe_load(configs["shared-facility-config"]["config.yaml"])
        self.assertEqual(config["manageAuth"], {"type": "iam", "addr": config["services"]["base-iam"]})
        self.assertNotIn("portalAuth", config)
        self.assertNotIn("httpPortal", config["server"])
        rules = {rule["id"]: rule for rule in json.loads(configs["shared-routes"]["apply.json"])["rules"]}
        route = rules["shared-facility-manage"]["value"]
        self.assertEqual(route["hosts"], ["manage.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 11113)
        self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])
        prefix = "/api/shared/facility/manage/"
        self.assertEqual(len(set(route["uris"])), 43)
        self.assertTrue(all(path.startswith(prefix) for path in route["uris"]))
        self.assertIn(prefix + "pairing/approve", route["uris"])
        self.assertIn(prefix + "device/save", route["uris"])
        self.assertNotIn(prefix + "pairing/begin", route["uris"])
        self.assertNotIn(prefix + "preRegistration/claim", route["uris"])
        self.assertFalse(any(path.startswith(prefix + "terminal/") for path in route["uris"]))
        self.assertFalse(rules["shared-facility-portal"]["enabled"])


    def test_resource_employee_routes(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.resource.enabled=true,redis.address=redis:6379",
            "--set", "services.resource.config.extra.trustedStorageHosts[0]=storage.internal",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        docs = {(doc["kind"], doc["metadata"]["name"]): doc for doc in yaml.safe_load_all(rendered) if doc}
        ports = docs["Service", "shared-resource"]["spec"]["ports"]
        self.assertIn({"name": "manage", "port": 11108, "targetPort": "manage"}, ports)
        config = yaml.safe_load(docs["ConfigMap", "shared-resource-config"]["data"]["config.yaml"])
        self.assertIn("shared-approval", config["services"])
        self.assertEqual(config["extra"]["trustedStorageHosts"], ["storage.internal"])
        self.assertEqual(config["manageAuth"], {"type": "iam", "addr": config["services"]["base-iam"]})
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        by_id = {rule["id"]: rule for rule in rules}
        route = by_id["shared-resource-manage"]["value"]
        self.assertEqual(route["hosts"], ["manage.test"])
        self.assertEqual(route["upstream"]["nodes"][0]["port"], 11108)
        self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])
        self.assertFalse(by_id["shared-resource-portal"]["enabled"])
        # 当前员工业务契约的路径须完整保留，健康探针由集群单独处理。
        api = CHART.parents[2] / "backend/api/shared/resource/v1"
        paths = set()
        for source in ("auto_service.proto", "plus_service.proto"):
            paths.update(re.findall(r'(?:get|post|put|delete|patch)\s*:\s*"([^"]+)"', (api / source).read_text()))
        self.assertEqual(set(route["uris"]), paths - {"/api/shared/resource/manage/health"})

    def test_approval_restricts_both_gateways_to_public_http(self):
        rendered = subprocess.check_output([
            "helm", "template", "shared", str(CHART), "-n", "dev-shared",
            "--set", "services.approval.enabled=true,services.approval.image=shared-approval:test",
            "--set", "gateway.manageHost=manage.test,gateway.portalHost=portal.test",
        ], text=True)
        docs = {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(rendered) if d}
        cfg = yaml.safe_load(docs["ConfigMap", "shared-approval-config"]["data"]["config.yaml"])
        self.assertTrue(cfg["data"]["noCreateSchema"])
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": cfg["services"]["base-iam"]})
        ports = docs["Service", "shared-approval"]["spec"]["ports"]
        self.assertCountEqual([p["port"] for p in ports], [10106, 11106, 12106])
        rules = json.loads(docs["ConfigMap", "shared-routes"]["data"]["apply.json"])["rules"]
        by_id = {rule["id"]: rule for rule in rules}
        root = CHART.parents[2]
        api = root / "backend/api/shared/approval/v1"
        paths = {path for src in api.glob("*service.proto") for path in
                 re.findall(r'(?:get|post|put|delete|patch)\s*:\s*"([^"]+)"', src.read_text())}
        for role, port, count in (("manage", 11106, 54), ("portal", 12106, 8)):
            route = by_id["shared-approval-" + role]["value"]
            prefix = "/api/shared/approval/" + role + "/"
            expected = {p for p in paths if p.startswith(prefix)} - {prefix + "health"}
            self.assertEqual(len(expected), count)
            self.assertCountEqual(route["uris"], expected)
            self.assertEqual(route["hosts"], [role + ".test"])
            self.assertEqual(route["upstream"]["nodes"][0]["port"], port)
            self.assertNotIn("regex_uri", route["plugins"]["proxy-rewrite"])
            stripped = route["plugins"]["proxy-rewrite"]["headers"]["remove"]
            self.assertEqual("X-Md-Global-Identity" in stripped, role == "manage")
            if role == "portal":
                gateway = (root / "deploy/docker/member-web/nginx.conf.template").read_text()
                pattern = next(line.split()[2] for line in gateway.splitlines() if "location ~ ^" + prefix in line)
                self.assertTrue(all(re.fullmatch(pattern, path) for path in expected))
