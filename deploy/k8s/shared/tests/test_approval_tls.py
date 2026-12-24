"""在 Helm 渲染结果上核对审批至工作流的两种 mTLS 接入。"""
import json
import shutil
import subprocess
import unittest
from pathlib import Path

import yaml


K8S = Path(__file__).resolve().parents[2]
EXAMPLES = K8S / "examples"
TLS = EXAMPLES / "approval"


def render(chart, *args):
    text = subprocess.check_output([
        "helm", "template", chart, str(K8S / chart), "-n", f"dev-{chart}", *args,
    ], text=True)
    return {(d["kind"], d["metadata"]["name"]): d for d in yaml.safe_load_all(text) if d}


def config(docs, name):
    return yaml.safe_load(docs["ConfigMap", name + "-config"]["data"]["config.yaml"])


class ApprovalTLSTest(unittest.TestCase):
    def check_pod(self, docs, service):
        template = docs["Deployment", service]["spec"]["template"]
        pod = template["spec"]
        volumes = {v["name"]: v["secret"]["secretName"] for v in pod["volumes"] if "secret" in v}
        self.assertEqual(set(volumes.values()), {service + "-runtime"})
        mounts = pod["containers"][0]["volumeMounts"]
        self.assertTrue(all(m["readOnly"] for m in mounts))
        paths = {m["mountPath"]: m for m in mounts}
        self.assertEqual(len(paths), len(mounts))
        self.assertIn(paths["/run/service-secret"]["name"], volumes)
        for filename, source in (("zz-10-deploy", "config"), ("zz-90-secret", "credentials")):
            mount = paths[f"/etc/oipivot/{service.split('-')[1]}/{filename}.yaml"]
            self.assertEqual((mount["name"], mount["subPath"]), (source, "config.yaml"))
        routes = docs["ConfigMap", service.split("-")[0] + "-routes"]["data"]["apply.json"]
        rules = [r for r in json.loads(routes)["rules"] if r["enabled"] and r["id"].startswith(service)]
        self.assertEqual(
            {r.get("parameters", {}).get("port") or r["value"]["upstream"]["nodes"][0]["port"] for r in rules},
            {11010} if service == "base-workflow" else {11106, 12106},
        )
        self.assertNotIn("13010", routes)
        return template["metadata"]["labels"]

    def test_main_and_mixed(self):
        for mode in ("main", "mixed"):
            with self.subTest(mode=mode):
                base = render("base", "-f", EXAMPLES / "base-values.yaml", "-f", TLS / f"{mode}-base.yaml")
                shared = render("shared", "-f", TLS / f"{mode}-shared.yaml")
                workflow, approval = config(base, "base-workflow"), config(shared, "shared-approval")
                self.assertEqual(workflow["workflow"], approval["workflow"])
                self.assertEqual(workflow["extra"]["approvalSPIFFEID"],
                                 "spiffe://cluster.local/ns/dev-shared/sa/shared-approval")
                server = self.check_pod(base, "base-workflow")
                client = self.check_pod(shared, "shared-approval")
                ports = base["Service", "base-workflow"]["spec"]["ports"]
                self.assertEqual({p["port"] for p in ports}, {10010, 11010, 14010})
                policy = base["NetworkPolicy", "base-workflow"]["spec"]
                self.assertEqual(policy["podSelector"], {"matchLabels": server})
                if mode == "main":
                    self.assertNotIn("approvalGRPC", workflow["extra"])
                    self.assertNotIn("workflowTLS", approval["extra"])
                    listener = workflow["server"]["grpc"]
                    cert = approval["grpcClientTLS"]
                    self.assertEqual(cert["serverNames"], {"base-workflow": "base-workflow"})
                    target, port = "base-workflow", 10010
                    rule = policy["ingress"][-1]
                else:
                    self.assertNotIn("mtls", workflow["server"].get("grpc", {}))
                    self.assertNotIn("grpcClientTLS", approval)
                    listener = workflow["extra"]["approvalGRPC"]
                    self.assertEqual(listener["addr"], "0.0.0.0:13010")
                    cert = approval["extra"]["workflowTLS"]
                    self.assertEqual(cert["serverName"], "base-workflow")
                    service = yaml.safe_load((TLS / "mixed-service.yaml").read_text())
                    self.assertEqual(service["metadata"]["namespace"], "dev-base")
                    self.assertEqual(service["spec"], {
                        "type": "ClusterIP", "selector": server,
                        "ports": [{"name": "grpc", "protocol": "TCP", "port": 13010, "targetPort": 13010}],
                    })
                    target, port = service["metadata"]["name"], 13010
                    patch = yaml.safe_load((TLS / "mixed-policy.patch.yaml").read_text())
                    self.assertEqual(patch[1]["value"], policy["ingress"][0]["from"])
                    self.assertEqual(patch[2], {"op": "add", "path": "/spec/ingress/0/ports",
                                               "value": [{"protocol": "TCP", "port": p} for p in (10010, 11010)]})
                    rule = patch[3]["value"]
                self.assertEqual(approval["services"]["base-workflow"], f"{target}.dev-base.svc.cluster.local:{port}")
                self.assertEqual(rule, {
                    "from": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "dev-shared"}},
                              "podSelector": {"matchLabels": client}}],
                    "ports": [{"protocol": "TCP", "port": port}],
                })
                paths = {"certFile": "/run/service-secret/tls.crt", "keyFile": "/run/service-secret/tls.key"}
                self.assertEqual(listener["mtls"], {**paths, "clientCAFile": "/run/service-secret/ca.crt"})
                self.assertEqual({k: cert[k] for k in ("certFile", "keyFile", "caFile")},
                                 {**paths, "caFile": "/run/service-secret/ca.crt"})

    @unittest.skipUnless(shutil.which("kubectl"), "额外的本地补丁验证需要 kubectl")
    def test_mixed_keeps_existing_task_access(self):
        base = render("base", "-f", EXAMPLES / "base-values.yaml", "-f", EXAMPLES / "task-base-values.yaml",
                      "-f", TLS / "mixed-base.yaml", "--set-json",
                      'services.workflow.config.extra.runtimeCallers=["base-knowledge","shared-task","shared-approval"]')
        shared = render("shared", "-f", EXAMPLES / "task-shared-values.yaml", "-f", TLS / "mixed-shared.yaml")
        self.assertEqual(config(shared, "shared-task")["services"]["base-workflow"],
                         "base-workflow.dev-base.svc.cluster.local:10010")
        original = base["NetworkPolicy", "base-workflow"]
        patched = subprocess.check_output([
            "kubectl", "patch", "--local", "-f", "-", "--type=json", "--patch-file",
            str(TLS / "mixed-policy.patch.yaml"), "-o", "json",
        ], input=json.dumps(original), text=True)
        ingress = json.loads(patched)["spec"]["ingress"]
        self.assertEqual(ingress[1:-1], original["spec"]["ingress"][1:])
        self.assertEqual([[p["port"] for p in rule["ports"]] for rule in ingress],
                         [[10010, 11010], [14010], [11010], [10010], [13010]])
