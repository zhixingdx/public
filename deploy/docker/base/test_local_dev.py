import contextlib
import io
import json
import stat
import tempfile
import unittest
from pathlib import Path

import local_dev


class LocalDevTest(unittest.TestCase):
    def test_seed_primary_keys_fit_sonyflake_varchar15(self):
        for item in local_dev.SEED_ACCOUNTS:
            for field in ("staff_id", "user_id", "member_id", "auth_id"):
                if field in item:
                    self.assertLessEqual(len(item[field].encode("utf-8")), 15, f"{item['key']}.{field} 超过 15 字节")
            for ident_id, _, _ in item.get("identities", ()):
                self.assertLessEqual(len(ident_id.encode("utf-8")), 15, f"{ident_id} 超过 15 字节")

    def test_select_apply_targets_guards_mass_image_builds(self):
        many = {"images": [f"base-s{i}" for i in range(6)], "projects": ["tenant-web"]}
        with self.assertRaises(ValueError):
            local_dev.select_apply_targets(many, "", "", allow_all=False)
        svcs, projs = local_dev.select_apply_targets(many, "", "", allow_all=True)
        self.assertEqual(len(svcs), 6)
        self.assertEqual(projs, ["tenant-web"])
        svcs, projs = local_dev.select_apply_targets(many, "shared-payment,base-iam", "none" if False else "")
        self.assertEqual(svcs, ["shared-payment", "base-iam"])

    def test_override_yaml_locks_local_image_and_readonly_dist(self):
        svc_yaml = local_dev.service_override_yaml("shared-payment", "local/shared-payment:dev")
        self.assertIn("image: local/shared-payment:dev", svc_yaml)
        self.assertIn("pull_policy: never", svc_yaml)
        host_yaml = local_dev.host_override_yaml("tenant-web", Path("/tmp/oip dist"))
        self.assertIn('"/tmp/oip dist:/usr/share/nginx/html:ro"', host_yaml)

    def test_account_file_permissions_and_stdout_no_secret_leak(self):
        secret_pw = "TopSecret-UniqueToken-987654"
        with tempfile.TemporaryDirectory() as tmp:
            account_file = Path(tmp) / ".local" / "acceptance-accounts.json"
            local_dev.write_account_file(account_file, secret_pw, member_seeded=True)
            self.assertEqual(stat.S_IMODE(account_file.stat().st_mode), 0o600)
            saved = json.loads(account_file.read_text(encoding="utf-8"))
            self.assertEqual(saved["password"], secret_pw)
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                local_dev.print_seed_summary(account_file, member_seeded=False)
            output = buf.getvalue()
            self.assertNotIn(secret_pw, output)
            self.assertIn("跳过（shared-member 未建表）", output)

    def test_clean_sql_only_touches_seeded_keys(self):
        clean = local_dev.build_clean_sql()
        for statement in clean.values():
            self.assertNotIn("tw-demo-user", statement)
            self.assertNotIn("tw-demo-east", statement)
            self.assertNotIn("tw-local-east", statement)

    def test_collect_status_rows_skips_unstarted_mass_images(self):
        many = {"images": [f"base-s{i}" for i in range(10)], "projects": []}
        self.assertEqual(local_dev.collect_status_rows(many, {}), [])
        few = {"images": ["shared-payment"], "projects": ["tenant-web"]}
        rows = local_dev.collect_status_rows(few, {})
        self.assertEqual([r["target"] for r in rows], ["shared-payment", "tenant-web"])


if __name__ == "__main__":
    unittest.main()
