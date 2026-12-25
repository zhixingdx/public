"""检查实际发布的 Prometheus 配置和容量规则，需要 Helm、PyYAML 和 promtool。"""
import json
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

CHART = Path(__file__).resolve().parents[1]
TARGETS = {"node": ["node:9100"], "pvc": ["volumes:8080"], "etcd": ["member:2381"], "audit": ["collector:8888"]}


def render(**monitoring):
    values = {"gateway": {"managed": False}, "monitoring": monitoring}
    output = subprocess.check_output(
        ["helm", "template", "lgtm", str(CHART), "-n", "observability", "-f", "-",
         "--show-only", "templates/config.yaml"], input=json.dumps(values), text=True, stderr=subprocess.PIPE,
    )
    return yaml.safe_load(output)["data"]


class StorageTest(unittest.TestCase):
    def test_local_only_by_default(self):
        data = render()
        config = yaml.safe_load(data["prometheus.yaml"])
        self.assertNotIn("alerting", config)
        self.assertNotIn("scrape_configs", config)
        rules = yaml.safe_load(data["volume-rules.yaml"])
        self.assertEqual({g["name"] for g in rules["groups"]}, {"observability-volume"})
        self.assertIn("ObservabilityVolumeMetricsMissing", data["volume-rules.yaml"])

    def test_select_sources(self):
        data = render(targets={"node": ["node:9100"]})
        groups = yaml.safe_load(data["volume-rules.yaml"])["groups"]
        self.assertEqual({g["name"] for g in groups}, {"observability-volume", "oipivot-node", "oipivot-storage"})
        for invalid in ({"targets": {"unknown": ["bad:123"]}}, {"alertmanagerTargets": ["http://bad"]},
                        {"targets": {"node": ["bad:65536"]}}, {"targets": {"audit": "collector:8888"}}):
            with self.subTest(invalid=invalid), self.assertRaises(subprocess.CalledProcessError):
                render(**invalid)

    def test_promtool(self):
        data = render(targets=TARGETS, alertmanagerTargets=["alerts:9093"])
        config = yaml.safe_load(data["prometheus.yaml"])
        self.assertEqual(config["alerting"]["alertmanagers"][0]["static_configs"][0]["targets"], ["alerts:9093"])
        self.assertEqual({j["job_name"]: j["static_configs"][0]["targets"] for j in config["scrape_configs"]},
                         {"oipivot-" + name: targets for name, targets in TARGETS.items()})
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            rules = directory / "volume-rules.yaml"
            rules.write_text(data[rules.name])
            self.assertEqual(config["rule_files"], ["/otel-lgtm/volume-rules.yaml"])
            (directory / "prometheus.yaml").write_text(data["prometheus.yaml"].replace(config["rule_files"][0], str(rules)))
            subprocess.run(["promtool", "check", "config", "prometheus.yaml"], cwd=tmp, check=True)
            subprocess.run(["promtool", "check", "rules", CHART / "config/storage-rules.yaml"], cwd=tmp, check=True)
            (directory / "samples.yaml").write_text((CHART / "tests/samples.yaml").read_text())
            subprocess.run(["promtool", "test", "rules", "samples.yaml"], cwd=tmp, check=True)
