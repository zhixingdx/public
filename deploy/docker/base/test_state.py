import json
import stat
import tempfile
import unittest
from pathlib import Path

from state import TRANSFER_PROCESSOR, configure_login, upgrade_artifact_seeds, upgrade_local_service_config


class LoginPermissionsTest(unittest.TestCase):
    def test_generated_and_legacy_login_remain_readable_to_container(self):
        template = Path(__file__).with_name("login.example.yaml").read_text()
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "login.local.yaml"
            path.write_text(template)
            path.chmod(0o644)
            configure_login(path, template, "13800000000")
            generated = path.read_text()
            self.assertIn("adminPhone: '13800000000'", generated)
            self.assertTrue(path.stat().st_mode & stat.S_IROTH)

            path.chmod(0o600)
            configure_login(path, template, "")
            self.assertEqual(path.read_text(), generated)
            self.assertTrue(path.stat().st_mode & stat.S_IROTH)

            custom = generated + "  third_oauth: {}\n"
            path.write_text(custom)
            path.chmod(0o600)
            configure_login(path, template, "13900000000")
            self.assertEqual(path.read_text(), custom)
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)


class ArtifactSeedsTest(unittest.TestCase):
    def test_upgrade_preserves_credentials_and_custom_policies(self):
        old_policy = {"callerService": "base-static", "allowedProfileCodes": ["platform-files"],
                      "allowedTargetPrefixes": ["tenants"], "allowedOperationCodes": ["transfer"]}
        config = {"data": {"secret": "fixture"}, "extra": {"initProcessors": {"data": [TRANSFER_PROCESSOR]},
                  "initCallerPolicies": {"data": [old_policy]}}}
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "artifact.yaml"
            path.write_text(json.dumps(config))
            path.chmod(0o444)
            upgrade_artifact_seeds(path)
            updated = json.loads(path.read_text())
            self.assertEqual(updated["data"], config["data"])
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o444)
            policy, = updated["extra"]["initCallerPolicies"]["data"]
            self.assertEqual(policy["callerService"], "base-static:platform-files")
            self.assertEqual(policy["allowedTargetPrefixes"], ["artifact-transfer/tenants"])
            self.assertEqual(policy["allowedOperationCodes"], ["remote_transfer"])
            self.assertEqual([p["code"] for p in updated["extra"]["initProcessors"]["data"]],
                             ["transfer", "remote_transfer"])
            inode = path.stat().st_ino
            upgrade_artifact_seeds(path)
            self.assertEqual(inode, path.stat().st_ino)

            old_policy["allowedTargetPrefixes"] = ["custom"]
            custom = json.dumps(config)
            path.chmod(0o600)
            path.write_text(custom)
            upgrade_artifact_seeds(path)
            self.assertEqual(path.read_text(), custom)


class LocalServiceConfigTest(unittest.TestCase):
    def test_upgrades_only_old_defaults_and_is_idempotent(self):
        with tempfile.TemporaryDirectory() as directory:
            for filename in ("config.local.yaml", "artifact.yaml", "static.yaml"):
                with self.subTest(filename=filename):
                    path = Path(directory) / filename
                    bucket = {"endpoint": "https://files.example", "internal_endpoint": "http://object-store:9000",
                              "internal_endpoint_path_style": True}
                    config = {"data": {"secret": "fixture"}, "extra": {"project": "oipivot-local",
                              "auditProducer": {"unscopedTenant": "1000"}, "storage": {"platform": {"bucket": bucket}}}}
                    path.write_text(json.dumps(config))
                    path.chmod(0o440)
                    upgrade_local_service_config(path)
                    del config["extra"]["project"]
                    if filename == "static.yaml":
                        bucket["internalEndpoint"] = bucket.pop("internal_endpoint")
                        bucket["internalEndpointPathStyle"] = bucket.pop("internal_endpoint_path_style")
                    self.assertEqual(json.loads(path.read_text()), config)
                    self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o440)
                    inode = path.stat().st_ino
                    upgrade_local_service_config(path)
                    self.assertEqual(path.stat().st_ino, inode)

    def test_preserves_custom_storage_and_yaml(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "static.yaml"
            for bucket in ({"internal_endpoint": "https://custom", "internal_endpoint_path_style": True},
                           {"internal_endpoint": "http://object-store:9000", "internal_endpoint_path_style": False},
                           {"internal_endpoint": "http://object-store:9000", "internal_endpoint_path_style": True,
                            "internalEndpoint": "https://existing"}):
                config = {"extra": {"project": "custom", "storage": {"platform": {"bucket": bucket}}}}
                original = json.dumps(config)
                path.write_text(original)
                upgrade_local_service_config(path)
                self.assertEqual(path.read_text(), original)
            original = "extra: {}  # custom YAML"
            path.write_text(original)
            upgrade_local_service_config(path)
            self.assertEqual(path.read_text(), original)


if __name__ == "__main__":
    unittest.main()
