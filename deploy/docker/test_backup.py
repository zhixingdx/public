"""在隔离目录模拟停机状态、卷变更和空间不足，不连接 Docker。"""

import subprocess
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import backup


class BackupSpaceTest(unittest.TestCase):
    def test_cold_backup_rechecks_sources(self):
        volumes = {"mysql": "p_mysql", "redis": "p_redis"}
        for event in ("running", "restart", "mounted", "removed", "added", "replaced",
                      "during-copy", "scan-next", "copy-next", "stable"):
            with self.subTest(event=event), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                local = root / "state"
                local.mkdir()
                dest = root / "output"
                present = dict(volumes) if event.endswith("-next") else {"mysql": "p_mysql"}
                running = {"label=com.docker.compose.project=p"} if event == "running" else set()
                created = {"p_mysql": "t1", "p_redis": "t1"}

                def docker(*args):
                    if args[0] == "ps":
                        return ["container"] if args[-1] in running else []
                    self.assertEqual(args[:2], ("volume", "inspect"))
                    if args[-1] not in created:
                        raise subprocess.CalledProcessError(1, args)
                    return [created[args[-1]]]

                def estimate(volume, image):
                    if event == "scan-next":
                        self.assertEqual(volume, "p_mysql")
                        del created["p_redis"]
                    if event == "restart":
                        running.add("label=com.docker.compose.project=p")
                    elif event == "mounted":
                        running.add("volume=p_mysql")
                    elif event == "removed":
                        present.clear()
                    elif event == "added":
                        present.update(volumes)
                    elif event == "replaced":
                        created["p_mysql"] = "t2"
                    return 10240

                def copy(volume, image, archive):
                    archive.write_bytes(b"archive")
                    if event == "during-copy":
                        running.add("volume=" + volume)
                    if event == "copy-next":
                        self.assertEqual(volume, "p_mysql")
                        del created["p_redis"]

                with (
                    patch.object(backup, "ROOT", root),
                    patch.object(backup, "layout", return_value=(local, "p", volumes, "redis")),
                    patch.object(backup, "existing_volumes", side_effect=lambda _: dict(present)),
                    patch.object(backup, "check_material"),
                    patch.object(backup, "docker", side_effect=docker),
                    patch.object(backup.shutil, "disk_usage", return_value=SimpleNamespace(free=5 << 30)),
                    patch.object(backup, "volume_bytes", side_effect=estimate) as check,
                    patch.object(backup, "transfer", side_effect=copy) as transfer,
                ):
                    if event == "stable":
                        backup.backup(dest)
                        self.assertTrue((dest / "manifest.json").is_file())
                    else:
                        with self.assertRaisesRegex(SystemExit, "停止|卷"):
                            backup.backup(dest)
                        self.assertEqual(list(root.iterdir()), [local])
                    self.assertEqual(check.called, event != "running")
                    self.assertEqual(transfer.called, event in ("during-copy", "copy-next", "stable"))

    def test_preflight(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config = root / "config"
            config.mkdir()
            with (config / "sparse").open("wb") as f:
                f.truncate(100 << 20)
            with (
                patch.object(backup, "volume_bytes", return_value=2 << 30),
                patch.object(backup.shutil, "disk_usage") as usage,
            ):
                usage.return_value = SimpleNamespace(free=(2 << 30) + (10 << 20))
                with self.assertRaisesRegex(SystemExit, "空间不足"):
                    backup.check_capacity(root, [(config, "state")], ["mysql"], "redis")
                usage.return_value = SimpleNamespace(free=5 << 30)
                backup.check_capacity(root, [(config, "state")], ["mysql"], "redis")
            self.assertEqual(list(root.iterdir()), [config])

    def test_fail_closed_when_estimation_fails(self):
        no_total = patch.object(backup.subprocess, "check_output", return_value="no total")
        with no_total, self.assertRaisesRegex(SystemExit, "估算"):
            backup.volume_bytes("mysql", "redis")

    def test_only_exclude_platform_browser(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "browser").mkdir()
            (root / "browser" / "session").write_text("private")
            self.assertEqual(backup.config_bytes(root, "state"), root.lstat().st_size + 4096)
            self.assertGreater(backup.config_bytes(root, "tenant-state"), root.lstat().st_size + 8192)
