"""容量巡检不依赖真实集群或运维账号。"""

import json
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import capacity as c


class CapacityTest(unittest.TestCase):
    def test_thresholds(self):
        for used, code in ((69, 0), (70, 0), (80, 1), (85, 1), (90, 1), (100, 1)):
            with self.subTest(used=used):
                out = c.Report()
                out.disk("mysql", 100, 100 - used)
                self.assertEqual(out.code, code)
                if used >= 90:
                    self.assertIn("紧急", out.lines[0])
        out = c.Report()
        out.disk("mysql", 0, 0)
        self.assertEqual(out.code, 2)

    def test_trend_and_reset(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "samples"
            for hour, free, total, want in ((0, 90, 100, 0), (6, 80, 100, 1), (7, 79, 200, 0)):
                out = c.Report()
                out.disk("v", total, free)
                out.forecast(path, hour * 3600)
                self.assertEqual(out.code, want)
                if hour == 6:
                    self.assertIn("48", out.lines[-1])

    def test_kube_missing_and_disk_pressure(self):
        node = {
            "metadata": {"name": "a"},
            "status": {"conditions": [{"type": "DiskPressure", "status": "True"}]},
        }
        pvc = {"metadata": {"namespace": "base", "name": "db"}}
        summary = {
            "node": {"fs": {"capacityBytes": 200, "availableBytes": 150, "inodes": 100, "inodesFree": 4}},
            "pods": [
                {
                    "volume": [
                        {
                            "pvcRef": {"namespace": "base", "name": "db"},
                            "capacityBytes": 100,
                            "availableBytes": 10,
                        }
                    ]
                }
            ],
        }
        out = c.Report()
        with patch.object(c, "run_json", side_effect=[{"items": [node]}, {"items": [pvc]}, summary]):
            c.kubernetes(out, "fake", ["base"])
        self.assertEqual(out.code, 1)
        for key in ("DiskPressure", "inode", "base/db"):
            self.assertIn(key, " ".join(out.lines))
        with patch.object(
            c, "run_json", side_effect=[{"items": [node]}, {"items": [pvc]}, {"node": summary["node"]}]
        ):
            c.kubernetes(out, "fake", ["base"])
        self.assertEqual(out.code, 2)

    def test_df(self):
        self.assertEqual(c.df_values("Filesystem blocks used free\n/dev/root 100 15 80 15% /data"), (100, 80))
        with self.assertRaises(ValueError):
            c.df_values("No df")

    def test_no_silent_overwrite_or_history_loss(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "history"
            out = c.Report()
            out.disk("v", 100, 90)
            path.write_text("{}")
            with self.assertRaises((ValueError, KeyError)):
                out.forecast(path, 0)
            self.assertEqual(path.read_text(), "{}")
            path.unlink()
            out.forecast(path, 0)
            other = c.Report()
            other.disk("other", 100, 80)
            other.forecast(path, 3600)
            self.assertIn("v 数据", json.loads(path.read_text())["samples"])

    def test_backup_size_and_incomplete_archives(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            folder = root / "first"
            folder.mkdir()
            (folder / "manifest.json").write_text(
                json.dumps(
                    {"format": 1, "volumes": ["db"], "sha256": {"db.tar": "a", "config.tar.gz": "b"}}
                )
            )
            (folder / "config.tar.gz").touch()
            out = c.Report()
            c.backups(out, root)
            self.assertEqual(out.code, 2)
            (folder / "db.tar").touch()
            out = c.Report()
            c.backups(out, root)
            self.assertEqual(out.code, 2)
            (folder / "db.tar").write_bytes(b"data")
            (folder / "config.tar.gz").write_bytes(b"config")
            out = c.Report()
            with patch.object(c.os, "statvfs", return_value=SimpleNamespace(f_bavail=1, f_frsize=1024)):
                c.backups(out, root)
            self.assertEqual(out.code, 1)
            self.assertIn("1 份", out.lines[0])

    def test_missing_sampling_target(self):
        out = c.Report()
        with patch.object(c, "run", side_effect=["", "mysql"]):
            c.docker(out, "lost")
        self.assertEqual(out.code, 2)
        self.assertIn("未运行", out.lines[-1])
        with patch.object(c, "run", side_effect=["1 0 0", "file 500"]):
            out = c.Report()
            c.check_mysql(out, "mysql", "id")
            self.assertEqual(out.code, 1)
        out = c.Report()
        with patch.object(
            c,
            "run",
            side_effect=[
                "db mysql",
                "json-file ",
                "fs 100 30 70 30% /data",
                "fs 0 0 0 - /data",
                "1 1 2592000",
                "file 500",
                "mysql",
            ],
        ):
            c.docker(out, "demo")
        self.assertEqual(out.code, 1)
        self.assertIn("日志不限大小", out.lines[0])

    def test_partial_kubernetes_failure(self):
        out = c.Report()
        nodes = {"items": [{"metadata": {"name": "a"}, "status": {"conditions": []}}]}
        pvc = {"metadata": {"namespace": "base", "name": "db"}}
        stats = {
            "node": {"fs": None, "runtime": None},
            "pods": [{"volume": [{"pvcRef": pvc["metadata"], "capacityBytes": 100, "availableBytes": 1}]}],
        }
        with patch.object(
            c, "run_json", side_effect=[nodes, ValueError(), {"items": []}, {"items": [pvc]}, stats]
        ):
            c.kubernetes(out, "fake", ["forbidden", "empty", "base"])
        self.assertEqual(out.code, 2)
        for key in ("forbidden", "empty", "nodefs", "紧急", "base/db"):
            self.assertIn(key, " ".join(out.lines))

    def test_failed_history_write_leaves_no_staging_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            path = root / "history"
            out = c.Report()
            out.disk("v", 100, 75)
            out.forecast(path, 0)
            before = path.read_bytes()
            with patch.object(c.json, "dump", side_effect=OSError("disk full")), self.assertRaises(OSError):
                out.forecast(path, 7200)
            self.assertEqual([path], list(root.iterdir()))
            self.assertEqual(path.read_bytes(), before)

    def test_multi_node_claim_checks_each_mount(self):
        nodes = [{"metadata": {"name": name}, "status": {"conditions": [
            {"type": "DiskPressure", "status": "False"}
        ]}} for name in ("a", "b")]
        pvc = {"metadata": {"namespace": "base", "name": "db"}}

        def summary(free):
            vol = {"pvcRef": pvc["metadata"], "capacityBytes": 100, "availableBytes": free}
            return {"node": {"fs": {"capacityBytes": 200, "availableBytes": 160}},
                    "pods": [{"volume": [vol]}, {"volume": [vol]}]}

        for first, second in ((5, 80), (80, 5)):
            out = c.Report()
            with patch.object(c, "run_json", side_effect=[
                {"items": nodes}, {"items": [pvc]}, summary(first), summary(second),
            ]):
                c.kubernetes(out, "fake", ["base"])
            self.assertEqual(out.code, 1)
            self.assertEqual(sum("base/db" in line and "占用" in line for line in out.lines), 2)
            self.assertTrue(any("紧急" in line and "base/db" in line for line in out.lines))
