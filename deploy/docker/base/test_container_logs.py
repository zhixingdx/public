"""检查 Compose 最终生效的容器日志配置，不读取部署凭据或启动容器。"""
import json
import os
import subprocess
import unittest
from pathlib import Path

BASE = Path(__file__).resolve().parent
WEB = ("compose.yaml", "../tenant-web/compose.yaml", "../member-web/compose.yaml")
ROTATION = {"driver": "json-file", "options": {"max-size": "20m", "max-file": "5"}}


def render(*files, override=None, **env):
    cmd = ["docker", "compose", "--env-file", ".env.example", "--profile", "extended"]
    for file in files:
        cmd.extend(["-f", file])
    if override:
        cmd.extend(["-f", "-"])
    cmd.extend(["config", "--no-env-resolution", "--format", "json"])
    result = subprocess.check_output(cmd, cwd=BASE, env={**os.environ, **env}, input=override, text=True)
    return json.loads(result)["services"]


class ContainerLogsTest(unittest.TestCase):
    def check_rotation(self, services, *required):
        self.assertFalse(set(required).difference(services))
        self.assertEqual([name for name, spec in services.items() if spec.get("logging") != ROTATION], [])

    def test_base_and_overlays(self):
        for mode, overlays in (
            ("local", ()),
            ("disabled", ("compose.lite.yaml",)),
            ("header", ("compose.tenant-validity.jwt.yaml", "compose.trade.yaml", "compose.pickup.yaml",
                        "compose.domain.yaml", "../tenant-web/compose.domain.yaml")),
        ):
            with self.subTest(mode=mode):
                services = render(*WEB, *overlays, TENANT_VALIDITY_MODE=mode, OIPIVOT_LOCAL_DOMAIN="local.example.test")
                self.check_rotation(services, "web", "tenant-web", "member-web", "member-web-west",
                                    "base-iam", "shared-trade", "mysql", "object-bucket", "hydra-migrate")

    def test_trial(self):
        services = render("compose.yaml", "paas-trial.yaml")
        self.check_rotation(services, "temporal-schema", "temporal-namespace", "temporal")

    def test_openim(self):
        services = render("../openim/compose.yaml", OPENIM_MONGO_ROOT="test", OPENIM_MONGO_PASSWORD="test",
                          OPENIM_REDIS_PASSWORD="test", OPENIM_MINIO_PASSWORD="test", OPENIM_SECRET="test")
        self.check_rotation(services, "openim-kafka", "openim-api", "openim-crontask")

    def test_remote_driver_override(self):
        # 覆盖整个 logging，避免 json-file 的轮转参数传给其他驱动。
        services = render("compose.yaml", override="""
services:
  base-iam:
    logging: !override {driver: syslog, options: {syslog-address: "udp://logs.example.test:514"}}
  mysql:
    logging: !override {driver: syslog, options: {syslog-address: "udp://logs.example.test:514"}}
""")
        for name in ("base-iam", "mysql"):
            self.assertEqual(services[name]["logging"], {
                "driver": "syslog", "options": {"syslog-address": "udp://logs.example.test:514"},
            })
        self.assertEqual(services["web"]["logging"], ROTATION)


if __name__ == "__main__":
    unittest.main()
