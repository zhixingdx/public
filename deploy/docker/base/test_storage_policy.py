"""用真实 Compose 配置和隔离的临时 MinIO 检查存储策略。"""
import json
import os
import subprocess
import unittest
from pathlib import Path

BASE = Path(__file__).resolve().parent


def render(*overlays, **env):
    cmd = ["docker", "compose", "--env-file", ".env.example", "--profile", "extended", "-f", "compose.yaml"]
    for file in overlays:
        cmd.extend(["-f", file])
    cmd.extend(["config", "--no-env-resolution", "--format", "json"])
    result = subprocess.check_output(cmd, cwd=BASE, env={**os.environ, **env}, stderr=subprocess.PIPE)
    return json.loads(result)["services"]


class StoragePolicyTest(unittest.TestCase):
    def test_work_directory_opt_in(self):
        with self.assertRaises(subprocess.CalledProcessError) as missing:
            render("compose.workspace.yaml", OIPIVOT_WORK_DIR="")
        self.assertIn(b"OIPIVOT_WORK_DIR", missing.exception.stderr)
        root = "/srv/test-work"
        default = render("compose.binlog.dev.yaml")
        services = render("compose.binlog.dev.yaml", "compose.workspace.yaml", OIPIVOT_WORK_DIR=root)
        expected = {"base-artifact", "base-device", "base-static", "base-analysis", "base-knowledge", "shared-resource"}
        self.assertEqual({name for name, spec in services.items() if spec != default[name]}, expected)
        for name in expected:
            self.assertEqual(services[name]["volumes"], default[name]["volumes"] + [{
                "type": "bind", "source": f"{root}/{name}", "target": "/tmp", "bind": {"create_host_path": False},
            }])

    def test_binlog_opt_in(self):
        default = render()
        for mode, days in (("dev", 3), ("test", 7)):
            with self.subTest(mode=mode):
                services = render(f"compose.binlog.{mode}.yaml")
                for name in ("mysql", "identity-mysql"):
                    self.assertIsNone(default[name].get("command"))
                    command = [f"--binlog-expire-logs-seconds={days * 86400}"]
                    self.assertEqual(services[name], dict(default[name], command=command))

    def test_s3_new_bucket_rule_only_aborts_incomplete_uploads(self):
        policy = json.loads((BASE.parent / "s3-incomplete-uploads.example.json").read_text())
        self.assertEqual(policy["Rules"], [{
            "ID": "platform-abort-incomplete-uploads",
            "Status": "Enabled",
            "Filter": {"Prefix": ""},
            "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 7},
        }])

    def test_minio_new_and_existing_bucket(self):
        init = render()["object-bucket"]
        # config 导出时为下一次 Compose 插值转义了 $。在隔离容器内直接运行要还原。
        command = init["command"][0].replace("$$", "$")
        script = """
        minio server /data >/tmp/server.log 2>&1 &
        sh -ec "$1"
        echo keep | mc pipe local/platform-files/keep >/dev/null
        mc ilm rule add --prefix custom/ --expire-days 17 local/platform-files >/dev/null
        before=$(mc ilm rule export local/platform-files)
        sh -ec "$1"
        test "$before" = "$(mc ilm rule export local/platform-files)"
        test "$(mc cat local/platform-files/keep)" = keep
        echo "$before"
        """
        for override in (False, True):
            with self.subTest(override=override):
                extra = ["-e", "MINIO_API_STALE_UPLOADS_EXPIRY=240h"] if override else []
                cmd = ["docker", "run", "--rm", "--pull=never", "--network=none", "--tmpfs", "/data",
                       "--platform", "linux/amd64", "--add-host", "object-store:127.0.0.1",
                       "-e", "MINIO_ROOT_USER=test-root", "-e", "MINIO_ROOT_PASSWORD=test-password", *extra,
                       "--entrypoint", "timeout", init["image"], "35s", "sh", "-ec", script, "fixture", command]
                out = subprocess.check_output(cmd, text=True, stderr=subprocess.STDOUT, timeout=45)
                self.assertIn("分片清理策略需核对" if override else "分片清理阈值 24h", out)
                rules = json.loads(out.splitlines()[-1])["Rules"]
                self.assertEqual({r["Filter"]["Prefix"]: r["Expiration"]["Days"] for r in rules},
                                 {"tenants/temp/": 7, "video-compose/": 2, "custom/": 17})


if __name__ == "__main__":
    unittest.main()
