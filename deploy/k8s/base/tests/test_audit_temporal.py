"""按 Yimoka 生成的归档入口核对两种部署。只渲染配置，不连接运行库。"""
import json
import shutil
import subprocess
import unittest
from pathlib import Path

import yaml


DEPLOY = Path(__file__).resolve().parents[3]
K8S = DEPLOY / "k8s"
ADDRESS = "OIPIVOT_AUDIT_TEMPORAL_ADDRESS"
NAMESPACE = "OIPIVOT_AUDIT_TEMPORAL_NAMESPACE"


def archive_sources():
    # 用真实生产者核对部署清单，新增归档服务时不需要再手工维护一份测试列表。
    services = {
        "-".join(path.parts[-5:-3])
        for path in (DEPLOY.parent / "backend").glob("*/*/internal/data/auto_audit.go")
        if "EnqueueDeleteConfirmations(" in path.read_text()
    }
    if "base-iam" in services:
        services.add("platform-base-iam")
    return services


def render(chart, *args):
    text = subprocess.check_output(
        ["helm", "template", chart, str(K8S / chart), "-n", "dev-" + chart, *args], text=True)
    return {doc["metadata"]["name"]: doc["spec"]["template"]["spec"]
            for doc in yaml.safe_load_all(text) if doc and doc["kind"] == "Deployment"}


class AuditTemporalTest(unittest.TestCase):
    @unittest.skipUnless(shutil.which("docker"), "Compose 渲染需要 Docker Compose 插件")
    def test_compose(self):
        expected = archive_sources()
        self.assertIn("platform-base-iam", expected)
        for overlay in ("", "compose.lite.yaml", "compose.tenant-validity.jwt.yaml", "paas-trial.yaml"):
            with self.subTest(overlay=overlay):
                args = ["docker", "compose", "--env-file", ".env.example", "--profile", "extended", "-f", "compose.yaml"]
                if overlay:
                    args.extend(["-f", overlay])
                output = subprocess.check_output([*args, "config", "--no-env-resolution", "--format", "json"],
                                                 cwd=DEPLOY / "docker/base", text=True)
                services = json.loads(output)["services"]
                self.assertEqual({k for k, v in services.items() if ADDRESS in v.get("environment", {}) or
                                  NAMESPACE in v.get("environment", {})}, expected)
                for name in expected:
                    env = services[name]["environment"]
                    self.assertEqual((env[ADDRESS], env[NAMESPACE]), ("temporal:7233", "default"), name)
                    deps = services[name]["depends_on"]
                    self.assertEqual(deps["temporal"]["condition"], "service_healthy", name)
                    if overlay == "paas-trial.yaml":
                        self.assertEqual(deps["temporal-namespace"]["condition"], "service_completed_successfully", name)

    def test_helm(self):
        base = render("base", "-f", str(K8S / "examples/base-values.yaml"),
                      "--set", "shared.temporal=audit.test:7233,shared.temporalNamespace=audit-base",
                      "--set", "platformIAM.shared.temporal=platform.test:7233,platformIAM.shared.temporalNamespace=platform")
        args = ["--set", "gateway.managed=false,redis.address=redis:6379,temporal.address=shared.test:7233",
                "--set", "services.cart.config.services.base-audit-accounts=accounts:10012",
                "--set", "services.promotion.config.services.base-audit-accounts=accounts:10012",
                "--set", "services.task.config.workflow.namespace=tasks,services.task.config.workflow.hostPort=jobs.test:7233"]
        for key in yaml.safe_load((K8S / "shared/catalog.yaml").read_text()):
            args.extend(["--set", f"services.{key}.enabled=true,services.{key}.image=shared-{key}:test"])
        shared = render("shared", *args)
        found = set()
        for name, pod in {**base, **shared}.items():
            env = [v for v in pod["containers"][0].get("env", []) if v["name"] in (ADDRESS, NAMESPACE)]
            if not env:
                continue
            found.add(name)
            self.assertEqual(len(env), 2, name)
            address, namespace = ("audit.test:7233", "audit-base") if name in base else ("shared.test:7233", "dev-shared")
            if name == "platform-base-iam":
                address, namespace = "platform.test:7233", "platform"
            if name == "shared-task":
                address, namespace = "jobs.test:7233", "tasks"
            self.assertEqual({v["name"]: v["value"] for v in env}, {ADDRESS: address, NAMESPACE: namespace}, name)
            if name in base:
                self.assertIn(address, pod["initContainers"][0]["args"], name)
        self.assertEqual(found, archive_sources())

    def test_duplicate_base_env(self):
        for key in (ADDRESS, NAMESPACE):
            with self.subTest(key=key):
                proc = subprocess.run(
                    ["helm", "template", "base", str(K8S / "base"), "-f", str(K8S / "examples/base-values.yaml"),
                     "--set", f"services.user.env[0].name={key},services.user.env[0].value=other"],
                    capture_output=True, text=True)
                self.assertNotEqual(proc.returncode, 0)
                self.assertIn("请删除重复环境变量 " + key, proc.stderr)


if __name__ == "__main__":
    unittest.main()
