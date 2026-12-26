import base64
import importlib.util
import json
import os
import re
import secrets
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import domain

from state import (local_watch_step, CORE_SERVICES, EXTENDED_SERVICES, PROJECT_EXTENDED_SERVICES, REDIS_OVERRIDE_EXTENDED_SERVICES,
                   TRANSFER_PROCESSOR, check_material, configure_login, strip_legacy_project, upgrade_artifact_seeds, upgrade_local_service_config)


def load_init_local():
    path = Path(__file__).with_name("init-local.py")
    spec = importlib.util.spec_from_file_location("init_local", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


INIT_LOCAL = load_init_local()
LEGACY_EXTENDED_SERVICES = (
    "analysis", "crdt", "im", "notify", "ontology", "knowledge", "rtc", "stat", "subscription", "wechat", "workflow",
)


def create_minimal_core_material(root):
    """构造满足 check_material 核心组的最小本地凭据目录，模拟存量部署环境。"""
    def write(rel, content="fixture\n"):
        p = root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(content)

    def fields_json():
        key = base64.b64encode(secrets.token_bytes(32)).decode()
        return json.dumps({"active": "v1", "encryption": {"v1": key}, "index": key})

    def db_config(name):
        return json.dumps({"data": {"secret": secrets.token_hex(16),
                                    "database": {"driver": "mysql", "source": f"{name}:pw@tcp(mysql:3306)/{name}?parseTime=true"}}})

    for rel in ("db-root", "init.sql", "staff-password", "iam/login.local.yaml",
                "ca/key", "ca/cert", "web-tls/key.pem", "web-tls/cert.pem",
                "iam/password.pem", "user/password.pem",
                "tenant-identity/db-root", "tenant-identity/init.sql", "tenant-identity/iam/password.pem",
                "management/setup.sql", "dataset/setup.sql"):
        write(rel)
    for name in ("audit", "collector"):
        for file in ("key.pem", "cert.pem", "ca.pem"):
            write(f"{name}-tls/{file}")
    for name in CORE_SERVICES:
        write(f"{name}/config.local.yaml", db_config(name))
    for name in ("iam", "user", "tenant"):
        write(f"{name}/fields.json", fields_json())
    write("tenant-identity/iam/config.local.yaml", db_config("iam"))
    write("tenant-identity/iam/fields.json", fields_json())
    write("management/hydra.env", "DSN=mysql://hydra:pw@tcp(mysql:3306)/hydra\nSECRETS_SYSTEM=secret\n")
    write("management/temporal.env", "MYSQL_PWD=pw\n")
    write("management/storage.env", "MINIO_ROOT_USER=u\nMINIO_ROOT_PASSWORD=p\n")
    write("management/credentials.json", json.dumps({"accessKeyID": "u", "secretAccessKey": "p"}))
    write("management/fields.json", fields_json())
    write("management/artifact.yaml", db_config("artifact"))
    write("management/static.yaml", db_config("static"))
    write("dataset/config.local.yaml", db_config("dataset"))


class AuditTemporalTest(unittest.TestCase):
    def check_worker(self, path, service, audit):
        # 生成归档逻辑不会自动改写服务的 Wire。核对实际构建入口，防止只入队却无人补投。
        self.assertTrue("runtime.BindConfirmationOutbox(r.data.db)" in audit, "auto_audit.go 未绑定当前源库的确认队列")
        self.assertTrue("func NewGeneratedAuditSource(" in audit, "auto_audit.go 缺少 NewGeneratedAuditSource")
        source = f'return confirmation.Source{{Service: "{service}", Runtime: d.auditRuntime}}'
        self.assertTrue(source in audit, "auto_audit.go 的补投来源与服务名或审计运行时不匹配")
        provider = "NewGeneratedAuditSource"
        if service == "base-iam":
            provider = "NewIamAuditSource"
            roles = path.with_name("audit_source.go").read_text()
            self.assertIn("source := NewGeneratedAuditSource(d)", roles)
            self.assertIn("source.PlatformIAM = cfg.DisableJoinOpenings", roles)
        wire = (path.parents[2] / "cmd/app/wire_gen.go").read_text()
        binding = re.search(rf"(?m)^\s*(\w+) := data\.{provider}\(", wire)
        self.assertIsNotNone(binding, f"wire_gen.go 缺少 data.{provider}")
        app = re.search(rf"(?m)^\s*[\w ,]+ := confirmation\.NewApp\([^\n]*, {binding[1]}\)$", wire)
        self.assertIsNotNone(app, f"wire_gen.go 未将 data.{provider} 的结果交给 confirmation.NewApp")

    def test_archive_services(self):
        # make check 无需 Docker 或 Helm。对照生成的源库入口检查 Compose 和两套 Chart 的声明。
        deploy = Path(__file__).resolve().parents[2]
        sources = set()
        for path in (deploy.parent / "backend").glob("*/*/internal/data/auto_audit.go"):
            audit = path.read_text()
            if "EnqueueDeleteConfirmations(" not in audit:
                continue
            service = "-".join(path.parts[-5:-3])
            sources.add(service)
            with self.subTest(service=service):
                self.check_worker(path, service, audit)
        self.assertIn("base-iam", sources)
        sources.add("platform-base-iam")
        compose = Path(__file__).with_name("compose.yaml").read_text().split("\nservices:\n", 1)[1]
        services = re.findall(r"^  ([\w-]+):\n((?:^    .*\n|^\n)*)", compose, re.MULTILINE)
        self.assertEqual({name for name, body in services if "*audit-temporal" in body or "*audit-keys" in body}, sources)
        enabled = set()
        for chart in ("base", "shared"):
            catalog = (deploy / "k8s" / chart / "catalog.yaml").read_text()
            for key, body in re.findall(r"^([\w-]+):\n((?:^  .*\n)*)", catalog, re.MULTILINE):
                if "auditConfirmations: true" in body:
                    enabled.add("platform-base-iam" if key == "platform-iam" else f"{chart}-{key}")
        self.assertEqual(enabled, sources)


class WorkflowTLSMaterialTest(unittest.TestCase):
    def test_cart_credentials_are_opt_in_and_do_not_replace_existing_material(self):
        with tempfile.TemporaryDirectory() as name, patch.dict(os.environ, OIPIVOT_CART_PROFILE=""):
            root = Path(name)
            self.assertNotIn("shared-cart", INIT_LOCAL.selected_extensions(root))
            INIT_LOCAL.initialize_extended(root, ("shared-trade",))
            directory = root / "commerce-tls"
            bundle = directory / "catalog-server-tls/clients.pem"
            client = directory / "cart-client-tls"
            original = {path: path.read_bytes() for path in directory.glob("*/*.pem")}
            self.assertFalse(client.exists())
            listener, trade = root / "cart-server-tls", root / "cart-trade-tls"
            self.assertFalse(listener.exists() or trade.exists())
            os.environ["OIPIVOT_CART_PROFILE"] = "extended"
            with self.assertRaisesRegex(SystemExit, "cart-account-tls"):
                INIT_LOCAL.selected_extensions(root)
            account = root / "cart-account-tls"
            self.assertFalse(account.exists())
            account.mkdir()
            for f in ("cert.pem", "key.pem", "ca.pem"):
                (account / f).write_text("managed")
            self.assertIn("shared-cart", INIT_LOCAL.selected_extensions(root))
            INIT_LOCAL.initialize_extended(root, ("shared-cart",))
            self.assertEqual(bundle.read_bytes(), original[bundle] + (client / "ca.pem").read_bytes())
            for path, content in original.items():
                if path != bundle:
                    self.assertEqual(content, path.read_bytes())
            self.assertEqual((client / "catalog-ca.pem").read_bytes(), (bundle.parent / "ca.pem").read_bytes())
            san = subprocess.check_output(["openssl", "x509", "-in", client / "cert.pem", "-noout",
                                           "-ext", "subjectAltName"], text=True)
            self.assertEqual(san.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-cart")
            subprocess.run(["openssl", "verify", "-purpose", "sslclient", "-CAfile", bundle, client / "cert.pem"],
                           check=True, capture_output=True)
            payment_ca = directory / "payment-server-tls/clients.pem"
            self.assertNotEqual(subprocess.run(["openssl", "verify", "-CAfile", payment_ca, client / "cert.pem"],
                                               capture_output=True).returncode, 0)
            local = root / "extended/shared-cart/config.yaml"
            ca = listener / "ca.pem"
            san = subprocess.check_output(["openssl", "x509", "-in", trade / "cert.pem", "-noout",
                                           "-ext", "subjectAltName"], text=True)
            self.assertEqual(san.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-trade")
            subprocess.run(["openssl", "verify", "-purpose", "sslserver", "-verify_hostname", "shared-cart",
                            "-CAfile", trade / "ca.pem", listener / "cert.pem"], check=True, capture_output=True)
            subprocess.run(["openssl", "verify", "-purpose", "sslclient", "-CAfile", ca, trade / "cert.pem"],
                           check=True, capture_output=True)
            for other in (directory / "trade-client-tls", client):
                self.assertNotEqual(subprocess.run(["openssl", "verify", "-CAfile", ca, other / "cert.pem"],
                                                   capture_output=True).returncode, 0)
            material = (local, client / "key.pem", account / "key.pem", listener / "key.pem", trade / "key.pem", ca)
            before = [p.read_bytes() for p in material]
            os.environ["OIPIVOT_CART_PROFILE"] = ""
            INIT_LOCAL.initialize_extended(root, ("shared-catalog",))
            self.assertEqual(original[bundle], bundle.read_bytes())
            INIT_LOCAL.initialize_extended(root, ("shared-cart",))
            self.assertEqual(before, [p.read_bytes() for p in material])
            (listener / "key.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.initialize_extended(root, ("shared-cart",))
            self.assertEqual((account / "key.pem").read_text(), "managed")

    def test_promotion_credentials_are_opt_in_and_do_not_replace_existing_material(self):
        with tempfile.TemporaryDirectory() as name, patch.dict(os.environ, OIPIVOT_PROMOTION_PROFILE=""):
            root = Path(name)
            self.assertNotIn("shared-promotion", INIT_LOCAL.selected_extensions(root))
            INIT_LOCAL.initialize_extended(root, ("shared-trade",))
            directory = root / "commerce-tls"
            bundle = directory / "catalog-server-tls/clients.pem"
            client = directory / "promotion-client-tls"
            original = {path: path.read_bytes() for path in directory.glob("*/*.pem")}
            self.assertFalse(client.exists())
            listener, trade = root / "promotion-server-tls", root / "promotion-trade-tls"
            self.assertFalse(listener.exists() or trade.exists())
            os.environ["OIPIVOT_PROMOTION_PROFILE"] = "extended"
            with self.assertRaisesRegex(SystemExit, "promotion-account-tls"):
                INIT_LOCAL.selected_extensions(root)
            account = root / "promotion-account-tls"
            self.assertFalse(account.exists())
            account.mkdir()
            for f in ("cert.pem", "key.pem", "ca.pem"):
                (account / f).write_text("managed")
            self.assertIn("shared-promotion", INIT_LOCAL.selected_extensions(root))
            INIT_LOCAL.initialize_extended(root, ("shared-promotion",))
            self.assertEqual(bundle.read_bytes(), original[bundle] + (client / "ca.pem").read_bytes())
            for path, content in original.items():
                if path != bundle:
                    self.assertEqual(content, path.read_bytes())
            self.assertEqual((client / "catalog-ca.pem").read_bytes(), (bundle.parent / "ca.pem").read_bytes())
            san = subprocess.check_output(["openssl", "x509", "-in", client / "cert.pem", "-noout",
                                           "-ext", "subjectAltName"], text=True)
            self.assertEqual(san.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-promotion")
            subprocess.run(["openssl", "verify", "-purpose", "sslclient", "-CAfile", bundle, client / "cert.pem"],
                           check=True, capture_output=True)
            payment_ca = directory / "payment-server-tls/clients.pem"
            self.assertNotEqual(subprocess.run(["openssl", "verify", "-CAfile", payment_ca, client / "cert.pem"],
                                               capture_output=True).returncode, 0)
            local = root / "extended/shared-promotion/config.yaml"
            ca = listener / "ca.pem"
            san = subprocess.check_output(["openssl", "x509", "-in", trade / "cert.pem", "-noout",
                                           "-ext", "subjectAltName"], text=True)
            self.assertEqual(san.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-trade")
            subprocess.run(["openssl", "verify", "-purpose", "sslserver", "-verify_hostname", "shared-promotion",
                            "-CAfile", trade / "ca.pem", listener / "cert.pem"], check=True, capture_output=True)
            subprocess.run(["openssl", "verify", "-purpose", "sslclient", "-CAfile", ca, trade / "cert.pem"],
                           check=True, capture_output=True)
            for other in (directory / "trade-client-tls", client):
                self.assertNotEqual(subprocess.run(["openssl", "verify", "-CAfile", ca, other / "cert.pem"],
                                                   capture_output=True).returncode, 0)
            material = (local, client / "key.pem", account / "key.pem", listener / "key.pem", trade / "key.pem", ca)
            before = [p.read_bytes() for p in material]
            os.environ["OIPIVOT_PROMOTION_PROFILE"] = ""
            INIT_LOCAL.initialize_extended(root, ("shared-catalog",))
            self.assertEqual(original[bundle], bundle.read_bytes())
            INIT_LOCAL.initialize_extended(root, ("shared-promotion",))
            self.assertEqual(before, [p.read_bytes() for p in material])
            (listener / "key.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.initialize_extended(root, ("shared-promotion",))
            self.assertEqual((account / "key.pem").read_text(), "managed")

    def test_project_ai_mutual_identity_and_run_field_key(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            create_minimal_core_material(root)
            services = ("shared-ai", "shared-project")
            INIT_LOCAL.initialize_extended(root, services)
            INIT_LOCAL.prepare_model_tls(root)
            check_material(root, True, services)
            fields = root / "extended/shared-ai/fields.json"
            original = fields.read_bytes()
            keys = json.loads(original)
            self.assertNotEqual(keys["encryption"][keys["active"]], keys["index"])
            with self.assertRaises(FileExistsError):
                INIT_LOCAL.create_field_keys(fields)
            tls = root / "project-ai-tls"
            ca = tls / "shared-ai/ca.pem"
            self.assertNotEqual(ca.read_bytes(), (root / "model-client-tls/ca.pem").read_bytes())
            compose = Path(__file__).with_name("compose.yaml").read_text()
            self.assertIn("/extended/shared-ai/fields.json:/run/secrets/ai-run-fields.json:ro", compose)
            for peer in services:
                folder = tls / peer
                self.assertEqual((folder / "ca.pem").read_bytes(), ca.read_bytes())
                san = subprocess.check_output(["openssl", "x509", "-in", folder / "cert.pem", "-noout",
                                               "-ext", "subjectAltName"], text=True)
                self.assertIn(f"DNS:{peer}", san)
                self.assertIn(f"URI:spiffe://oipivot.local/service/{peer}", san)
                for purpose in ("sslserver", "sslclient"):
                    subprocess.check_output(["openssl", "verify", "-purpose", purpose, "-CAfile", ca, folder / "cert.pem"])
                self.assertIn(f"/project-ai-tls/{peer}:/project-ai-tls:ro", compose)
            self.assertNotEqual((tls / "shared-ai/key.pem").read_bytes(), (tls / "shared-project/key.pem").read_bytes())
            INIT_LOCAL.initialize_extended(root, services)
            self.assertEqual(fields.read_bytes(), original)
            fields.unlink()
            with self.assertRaisesRegex(SystemExit, "extended/shared-ai/fields.json"):
                check_material(root, True, services)

    def test_local_workload_keys_are_isolated_and_reused(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.prepare_workflow_tls(root)
            client, server = (root / ("workflow-" + side + "-tls") for side in ("client", "server"))
            self.assertEqual((client / "ca.pem").read_bytes(), (server / "ca.pem").read_bytes())
            key = (client / "key.pem").read_bytes()
            self.assertNotEqual(key, (server / "key.pem").read_bytes())
            for folder in (client, server):
                self.assertCountEqual([item.name for item in folder.iterdir()], ["ca.pem", "cert.pem", "key.pem"])
            INIT_LOCAL.prepare_workflow_tls(root)
            self.assertEqual(key, (client / "key.pem").read_bytes())
            (server / "ca.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.prepare_workflow_tls(root)
            self.assertEqual(key, (client / "key.pem").read_bytes())

    def test_subscription_certificate_scope_and_reuse(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.initialize_extended(root, ("shared-trade",))
            self.assertTrue((root / "commerce-tls/fulfillment-client-tls/cert.pem").is_file())
            server = root / "subscription-server-tls"
            ca = (server / "ca.pem").read_bytes()
            for other in ("commerce-tls/trade-client-tls", "fulfillment-client-tls"):
                self.assertNotEqual(ca, (root / other / "ca.pem").read_bytes())
            keys = {}
            for peer in ("server", "catalog", "trade", "fulfillment"):
                folder = root / f"subscription-{peer}-tls"
                self.assertEqual({p.name for p in folder.iterdir()}, {"cert.pem", "ca.pem", "key.pem"})
                self.assertEqual(ca, (folder / "ca.pem").read_bytes())
                keys[peer] = (folder / "key.pem").read_bytes()
                san = subprocess.check_output(["openssl", "x509", "-in", folder / "cert.pem", "-noout",
                                               "-ext", "subjectAltName"], text=True)
                expected = "DNS:base-subscription" if peer == "server" else f"URI:spiffe://oipivot.local/service/shared-{peer}"
                self.assertEqual(san.splitlines()[-1].strip(), expected)
            self.assertEqual(len(set(keys.values())), 4)
            INIT_LOCAL.prepare_subscription_tls(root)
            self.assertEqual(keys["server"], (server / "key.pem").read_bytes())
            (server / "key.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.prepare_subscription_tls(root)

    def test_payment_only_mtls_then_trade(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.initialize_extended(root, ("payment",))
            config = json.loads((root / "extended/payment/config.yaml").read_text())
            self.assertNotIn("commerceTLS", config["extra"])
            directory = root / "commerce-tls"
            payment = directory / "payment-server-tls"
            self.assertEqual(set(directory.iterdir()), {payment})
            self.assertEqual((payment / "ca.pem").read_bytes(), (payment / "clients.pem").read_bytes())
            self.assertFalse((root / "subscription-server-tls").exists())
            self.assertFalse((payment / "ca.key").exists())
            original = {f: (payment / f).read_bytes() for f in ("cert.pem", "key.pem", "ca.pem")}
            # 增开交易后只交换信任根，再次初始化支付仍保留原有身份与交易信任。
            INIT_LOCAL.initialize_extended(root, ("shared-trade",))
            INIT_LOCAL.initialize_extended(root, ("payment",))
            for f, data in original.items():
                self.assertEqual((payment / f).read_bytes(), data)
            trade = directory / "trade-client-tls"
            self.assertNotEqual((trade / "ca.pem").read_bytes(), original["ca.pem"])
            for service in ("base-payment", "shared-catalog"):
                server = directory / (service.split("-")[1] + "-server-tls")
                subprocess.check_output(["openssl", "verify", "-purpose", "sslserver", "-verify_hostname", service,
                                         "-CAfile", trade / "servers.pem", server / "cert.pem"])
                subprocess.check_output(["openssl", "verify", "-purpose", "sslclient", "-CAfile",
                                         server / "clients.pem", trade / "cert.pem"])
            self.assertFalse((directory / "payment-client-tls").exists())
            (payment / "key.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.initialize_extended(root, ("payment",))

    def test_inventory_identity_does_not_replace_trade_or_extend_payment_trust(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.prepare_trade_tls(root)
            directory = root / "commerce-tls"
            server = directory / "catalog-server-tls"
            payment = directory / "payment-server-tls"
            before = {path: path.read_bytes() for path in directory.glob("*/*.pem")}
            INIT_LOCAL.initialize_extended(root, ("shared-inventory",))
            client = directory / "inventory-client-tls"
            self.assertEqual((client / "catalog-ca.pem").read_bytes(), (server / "ca.pem").read_bytes())
            self.assertNotEqual((client / "ca.pem").read_bytes(), (payment / "ca.pem").read_bytes())
            self.assertEqual((server / "clients.pem").read_bytes(),
                             (server / "ca.pem").read_bytes() + (client / "ca.pem").read_bytes())
            self.assertEqual((payment / "clients.pem").read_bytes(), (payment / "ca.pem").read_bytes() +
                             (directory / "trade-client-tls/ca.pem").read_bytes())
            self.assertFalse((client / "ca.key").exists())
            for path, data in before.items():
                self.assertEqual(path.read_bytes(), data)
            san = subprocess.check_output(["openssl", "x509", "-in", client / "cert.pem", "-noout",
                                           "-ext", "subjectAltName"], text=True)
            self.assertEqual(san.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-inventory")
            key = (client / "key.pem").read_bytes()
            INIT_LOCAL.initialize_extended(root, ("shared-inventory", "shared-catalog"))
            self.assertEqual(key, (client / "key.pem").read_bytes())
            (client / "key.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.initialize_extended(root, ("shared-inventory",))

    def test_fulfillment_scope_preserves_catalog_callers_and_does_not_extend_payment(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            directory = root / "commerce-tls"
            server = directory / "catalog-server-tls"
            payment = directory / "payment-server-tls"
            worker = directory / "fulfillment-client-tls"
            INIT_LOCAL.initialize_extended(root, ("shared-catalog",))
            self.assertFalse(worker.exists())
            old = {path: path.read_bytes() for path in directory.glob("*/*.pem")}
            INIT_LOCAL.initialize_extended(root, ("shared-catalog", "shared-fulfillment"))
            bundle = server / "clients.pem"
            self.assertEqual(bundle.read_bytes(), old[bundle] + (worker / "ca.pem").read_bytes())
            self.assertEqual((worker / "catalog-ca.pem").read_bytes(), (server / "ca.pem").read_bytes())
            self.assertFalse((worker / "ca.key").exists())
            self.assertEqual((payment / "clients.pem").read_bytes(), (payment / "ca.pem").read_bytes() +
                             (directory / "trade-client-tls/ca.pem").read_bytes())
            self.assertNotEqual((worker / "ca.pem").read_bytes(), (root / "fulfillment-server-tls/ca.pem").read_bytes())
            for path, data in old.items():
                if path != bundle:
                    self.assertEqual(path.read_bytes(), data)
            cert = worker / "cert.pem"
            san = subprocess.check_output(["openssl", "x509", "-in", cert, "-noout", "-ext", "subjectAltName"], text=True)
            self.assertEqual(san.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-fulfillment")
            for caller in ("trade", "inventory", "fulfillment"):
                leaf = directory / (caller + "-client-tls/cert.pem")
                subprocess.check_output(["openssl", "verify", "-purpose", "sslclient", "-CAfile", bundle, leaf])
            subprocess.check_output(["openssl", "verify", "-purpose", "sslserver", "-CAfile", worker / "catalog-ca.pem",
                                     server / "cert.pem"])
            self.assertNotEqual(subprocess.run(["openssl", "verify", "-purpose", "sslclient", "-CAfile",
                                                payment / "clients.pem", cert], capture_output=True).returncode, 0)
            before = {path: path.read_bytes() for path in directory.glob("*/*.pem")}
            for names in (("shared-inventory",), ("shared-catalog",), ("shared-fulfillment",), ("shared-catalog", "shared-fulfillment")):
                INIT_LOCAL.initialize_extended(root, names)
                for path, data in before.items():
                    self.assertEqual(path.read_bytes(), data)
            cert.unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.initialize_extended(root, ("shared-catalog", "shared-fulfillment"))

    def test_inventory_keeps_limits_absent_until_explicitly_configured(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.initialize_extended(root, ("shared-inventory",))
            source = root / "extended/shared-inventory/config.yaml"
            data = json.loads(source.read_text())
            self.assertNotIn("singleOwnerAdjustment", data.get("extra", {}))
            limits = {"perEventLimit": 3, "dailyLimit": 5}
            data.setdefault("extra", {})["singleOwnerAdjustment"] = limits
            source.write_text(json.dumps(data))
            INIT_LOCAL.initialize_extended(root, ("shared-inventory",))
            self.assertEqual(json.loads(source.read_text())["extra"]["singleOwnerAdjustment"], limits)

    def test_inventory_reservation_has_separate_server_and_client(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.prepare_trade_tls(root)
            INIT_LOCAL.prepare_catalog_clients(root)
            existing = {path: path.read_bytes() for path in (root / "commerce-tls").glob("*/*.pem")}
            INIT_LOCAL.initialize_extended(root, ("shared-inventory",))
            server, client = root / "inventory-server-tls", root / "inventory-trade-tls"
            for leaf, san, purpose in ((server, "DNS:shared-inventory", "sslserver"),
                                       (client, "URI:spiffe://oipivot.local/service/shared-trade", "sslclient")):
                self.assertFalse((leaf / "ca.key").exists())
                cert = leaf / "cert.pem"
                ext = subprocess.check_output(["openssl", "x509", "-in", cert, "-noout", "-ext", "subjectAltName"], text=True)
                self.assertEqual(ext.splitlines()[-1].strip(), san)
                subprocess.check_output(["openssl", "verify", "-purpose", purpose, "-CAfile", server / "ca.pem", cert])
            for path, contents in existing.items():
                self.assertEqual(contents, path.read_bytes())
                if path.name == "ca.pem":
                    self.assertNotEqual(contents, (server / "ca.pem").read_bytes())
            key = (client / "key.pem").read_bytes()
            INIT_LOCAL.initialize_extended(root, ("shared-inventory",))
            self.assertEqual((client / "key.pem").read_bytes(), key)
            (server / "key.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.initialize_extended(root, ("shared-inventory",))

    def test_stock_shipments_preserve_reservation_ca_and_keys(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            server, trade = root / "inventory-server-tls", root / "inventory-trade-tls"
            worker = root / "inventory-fulfillment-tls"
            INIT_LOCAL.prepare_stock_server_tls(root)
            # 模拟仅启用过交易预留的环境，取走新增文件后再次初始化。
            for path in worker.iterdir():
                path.unlink()
            worker.rmdir()
            (server / "clients.pem").unlink()
            previous = {p: p.read_bytes() for leaf in (server, trade) for p in leaf.iterdir()}
            INIT_LOCAL.prepare_stock_server_tls(root)
            for path, data in previous.items():
                self.assertEqual(path.read_bytes(), data)
            self.assertNotEqual((worker / "ca.pem").read_bytes(), (trade / "ca.pem").read_bytes())
            self.assertFalse((worker / "ca.key").exists())
            cert = worker / "cert.pem"
            ext = subprocess.check_output(["openssl", "x509", "-in", cert, "-noout", "-ext", "subjectAltName"], text=True)
            self.assertEqual(ext.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-fulfillment")
            for leaf in (worker, trade):
                subprocess.check_output(["openssl", "verify", "-purpose", "sslclient", "-CAfile", server / "clients.pem", leaf / "cert.pem"])
            subprocess.check_output(["openssl", "verify", "-purpose", "sslserver", "-CAfile", worker / "inventory-ca.pem", server / "cert.pem"])
            before = (server / "clients.pem").read_bytes()
            INIT_LOCAL.prepare_stock_server_tls(root)
            self.assertEqual((server / "clients.pem").read_bytes(), before)
            cert.unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.prepare_stock_server_tls(root)

    def test_fulfillment_optional_finance_does_not_rotate_trade(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.prepare_fulfillment_tls(root)
            trade, server, reader = (root / f"fulfillment-{key}-tls" for key in ("client", "server", "finance"))
            self.assertFalse(reader.exists())
            self.assertEqual((server / "clients.pem").read_bytes(), (server / "ca.pem").read_bytes())
            key = (trade / "key.pem").read_bytes()
            INIT_LOCAL.prepare_fulfillment_tls(root, finance=True)
            INIT_LOCAL.prepare_fulfillment_tls(root)
            self.assertEqual((trade / "key.pem").read_bytes(), key)
            self.assertEqual((reader / "fulfillment-ca.pem").read_bytes(), (server / "ca.pem").read_bytes())
            self.assertNotEqual((reader / "ca.pem").read_bytes(), (trade / "ca.pem").read_bytes())
            self.assertEqual((server / "clients.pem").read_bytes(),
                             (trade / "ca.pem").read_bytes() + (reader / "ca.pem").read_bytes())
            san = subprocess.check_output(["openssl", "x509", "-in", reader / "cert.pem", "-noout", "-ext", "subjectAltName"], text=True)
            self.assertEqual(san.splitlines()[-1].strip(), "URI:spiffe://oipivot.local/service/shared-finance")
            for leaf in (trade, reader):
                subprocess.check_output(["openssl", "verify", "-purpose", "sslclient", "-CAfile", server / "clients.pem", leaf / "cert.pem"])
            (reader / "cert.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.prepare_fulfillment_tls(root)

    def test_fulfillment_uses_a_separate_ca_and_preserves_trade(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            INIT_LOCAL.prepare_trade_tls(root)
            trade = root / "commerce-tls/trade-client-tls"
            existing = (trade / "key.pem").read_bytes()
            INIT_LOCAL.initialize_extended(root, ("shared-fulfillment",))
            client, server = (root / ("fulfillment-" + side + "-tls") for side in ("client", "server"))
            self.assertEqual((client / "ca.pem").read_bytes(), (server / "ca.pem").read_bytes())
            self.assertNotEqual((client / "ca.pem").read_bytes(), (trade / "ca.pem").read_bytes())
            key = (client / "key.pem").read_bytes()
            self.assertNotEqual(key, (server / "key.pem").read_bytes())
            INIT_LOCAL.initialize_extended(root, ("shared-fulfillment", "shared-trade"))
            self.assertEqual(existing, (trade / "key.pem").read_bytes())
            self.assertEqual(key, (client / "key.pem").read_bytes())
            (server / "ca.pem").unlink()
            with self.assertRaisesRegex(RuntimeError, "材料不完整"):
                INIT_LOCAL.initialize_extended(root, ("shared-fulfillment", "shared-trade"))


class LocalWatchTest(unittest.TestCase):
    def test_resume_only_own_first_activation(self):
        def step(mode, epoch, op, mixed=False):
            gate = {"mode": mode, "epoch": str(epoch), "operation_id": op}
            return local_watch_step({"bootstrapState": "FINALIZED", "global": gate, "mixed": mixed}, "p", "a")

        self.assertEqual(step("DRAINING", 0, "p"), "prepare")
        self.assertEqual(step("ACTIVE", 1, "a", True), "activate")
        self.assertEqual(step("ACTIVE", 1, "a"), "ready")
        with self.assertRaises(SystemExit):
            step("DRAINING", 2, "manual")
        with self.assertRaises(SystemExit):
            step("DRAINING", 0, "manual")
        with self.assertRaises(SystemExit):
            step("ACTIVE", 1, "manual", True)


class OfficialTenantTest(unittest.TestCase):
    def test_business_iam_upgrade(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            login = root / "iam/login.local.yaml"
            login.parent.mkdir()
            login.write_text(INIT_LOCAL.login_template("platform-password"))
            config = root / "tenant-identity/iam/config.local.yaml"
            config.parent.mkdir(parents=True)
            original = {"extra": {"initTenants": {"data": [{"id": "existing"}]}}, "data": {"secret": "existing"}}
            config.write_text(json.dumps(original))
            config.chmod(0o444)
            INIT_LOCAL.configure_official_tenant(root)
            self.assertEqual(json.loads(config.read_text()), original)
            configure_login(login, login.read_text(), "13800000000")
            INIT_LOCAL.configure_official_tenant(root)
            result = json.loads(config.read_text())
            self.assertEqual(result["data"], original["data"])
            existing, official = result["extra"]["initTenants"]["data"]
            self.assertEqual(existing, {"id": "existing"})
            self.assertEqual((official["id"], official["kind"], official["realm"]), ("10000", "official", "default"))
            self.assertEqual(official["adminPhone"], "13800000000")
            self.assertNotEqual(official["adminPassword"], "platform-password")
            INIT_LOCAL.configure_official_tenant(root, "13900000000")
            self.assertEqual(json.loads(config.read_text()), result)
            self.assertNotIn("10000", login.read_text())
            official["kind"] = "normal"
            config.chmod(0o600)
            config.write_text(json.dumps(result))
            with self.assertRaises(SystemExit):
                INIT_LOCAL.configure_official_tenant(root)


class LoginPermissionsTest(unittest.TestCase):
    def test_generated_and_legacy_login_remain_readable_to_container(self):
        template = INIT_LOCAL.login_template("fixture-password")
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "login.local.yaml"
            path.write_text(template)
            path.chmod(0o644)
            configure_login(path, template, "13800000000")
            generated = path.read_text()
            self.assertIn("adminPhone: '13800000000'", generated)
            self.assertIn("      timezone: Asia/Shanghai\n", generated)
            self.assertTrue(path.stat().st_mode & stat.S_IROTH)

            path.chmod(0o600)
            configure_login(path, template, "")
            self.assertEqual(path.read_text(), generated)
            self.assertTrue(path.stat().st_mode & stat.S_IROTH)

            path.write_text(template.replace("      timezone: Asia/Shanghai\n", ""))
            configure_login(path, template, "13800000000")
            self.assertEqual(path.read_text(), generated)

            legacy = generated.replace("      timezone: Asia/Shanghai\n", "")
            path.write_text(legacy)
            path.chmod(0o600)
            configure_login(path, template, "")
            self.assertEqual(path.read_text(), legacy)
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
            policy, device = updated["extra"]["initCallerPolicies"]["data"]
            self.assertEqual(device["callerService"], "base-device")
            self.assertEqual(device["allowedOperationCodes"], ["video_compose"])
            self.assertEqual(device["allowedTargetPrefixes"], ["video-compose"])
            self.assertEqual(policy["callerService"], "base-static:platform-files")
            self.assertEqual(policy["allowedTargetPrefixes"], ["artifact-transfer/tenants"])
            self.assertEqual(policy["allowedOperationCodes"], ["remote_transfer"])
            self.assertEqual([p["code"] for p in updated["extra"]["initProcessors"]["data"]],
                             ["transfer", "remote_transfer", "video_compose"])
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
    def test_storage_clients_receive_only_their_own_identity(self):
        with tempfile.TemporaryDirectory() as root, patch.dict("os.environ", {"PLATFORM_STORAGE_ORIGIN": "https://assets.example/"}):
            folder = Path(root)
            INIT_LOCAL.prepare_storage_clients(folder)
            for name in INIT_LOCAL.STORAGE_CLIENTS:
                cfg = json.loads((folder / (name + ".storage.yaml")).read_text())
                self.assertEqual(cfg["services"], {"base-static": "base-static:10004"})
                if name == "base-device":
                    self.assertEqual(cfg["extra"]["artifactOrigin"], "http://object-store:9000")
                store = cfg["data"]["objectStore"]
                self.assertEqual(store["mode"], "static")
                self.assertEqual(store["service"], name)
                self.assertEqual(store["host"], "https://assets.example/platform-files")
                self.assertTrue(store["s3Presign"]["confirmTemporary"])
                self.assertNotIn("secretKey", store)
            existing = folder / "base-static.storage.yaml"
            existing.unlink()
            existing.write_text("custom: keep-local")
            INIT_LOCAL.prepare_storage_clients(folder)
            self.assertEqual(existing.read_text(), "custom: keep-local")

    def test_device_storage_only_augments_original_defaults(self):
        with tempfile.TemporaryDirectory() as directory:
            folder = Path(directory)
            INIT_LOCAL.prepare_storage_clients(folder)
            path = folder / "base-device.storage.yaml"
            old = json.loads(path.read_text())
            del old["extra"]
            path.unlink()
            path.write_text(json.dumps(old))
            INIT_LOCAL.prepare_storage_clients(folder)
            self.assertEqual(json.loads(path.read_text())["extra"]["artifactOrigin"], "http://object-store:9000")
            inode = path.stat().st_ino
            INIT_LOCAL.prepare_storage_clients(folder)
            self.assertEqual(path.stat().st_ino, inode)
            path.unlink()
            path.write_text("{extra: {artifactOrigin: https://own.example}}")
            INIT_LOCAL.prepare_storage_clients(folder)
            self.assertIn("https://own.example", path.read_text())
            path.unlink()
            source = folder / "custom.yaml"
            source.write_text(json.dumps(old))
            path.symlink_to(source)
            INIT_LOCAL.prepare_storage_clients(folder)
            self.assertTrue(path.is_symlink())
            self.assertEqual(json.loads(source.read_text()), old)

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


    def test_explicit_project_upgrade_preserves_local_overrides(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            names = ("shared-approval", "shared-member", "shared-ai", "im", "shared-task", "shared-project")
            def path(service):
                return root / "extended" / service / "config.yaml"
            for service in names:
                path(service).parent.mkdir(parents=True)
                path(service).write_text(json.dumps({"extra": {}, "data": {"secret": "fixture"}}))
            path("im").write_text(json.dumps({"extra": {"notifyCallers": ["previous"]}}))
            path("shared-ai").write_text(json.dumps({"extra": {"boundCallers": ["previous", "shared-project"]}}))
            path("shared-project").write_text(json.dumps({"extra": {"processOwner": "school"}, "services": {"shared-approval": "custom:10106"}}))
            INIT_LOCAL.enable_project_dependencies(root)
            first = {s: path(s).read_bytes() for s in names}
            INIT_LOCAL.enable_project_dependencies(root)
            self.assertEqual(first, {s: path(s).read_bytes() for s in names})
            self.assertEqual(json.loads(first["im"])["extra"], {"notifyCallers": ["previous", "shared-project"]})
            self.assertEqual(json.loads(first["shared-project"])["services"]["shared-approval"], "custom:10106")
            self.assertNotIn("processOwner", json.loads(first["shared-project"])["extra"])
            self.assertEqual(json.loads(first["shared-approval"])["extra"]["officialTenantID"], "10000")
            self.assertEqual(json.loads(first["shared-member"])["data"], {"secret": "fixture"})
            self.assertNotIn("allowedMemberIDCallers", json.loads(first["shared-member"])["extra"])
            self.assertNotIn("memberDispatchTenants", json.loads(first["shared-task"])["extra"])
            self.assertEqual(json.loads(first["shared-ai"])["extra"]["boundCallers"], ["previous"])
            path("shared-ai").write_text("extra: {}")
            with self.assertRaises(SystemExit):
                INIT_LOCAL.enable_project_dependencies(root)
            self.assertEqual(path("shared-ai").read_text(), "extra: {}")

    def test_watch_policy_and_approval_are_bound_at_setup(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            with patch.dict("os.environ", APPROVAL_PROCESS_OWNER="", ELEARNING_PROCESS_OWNER="school"):
                INIT_LOCAL.initialize_extended(root, ("stat", "im", "shared-approval", "shared-elearning", "shared-assessment", "shared-member", "shared-task", "shared-operations", "shared-project", "shared-ai"))
            def config(service):
                return json.loads((root / "extended" / service / "config.yaml").read_text())
            self.assertEqual(config("im")["extra"]["notifyCallers"], ["shared-approval", "shared-task", "shared-project"])
            task = config("shared-task")["extra"]
            self.assertNotIn("officialTenantID", task)
            self.assertEqual(task["auditProducer"]["unscopedTenant"], "1000")
            self.assertEqual(task["memberTenants"], ["tw-local-east", "tw-local-west"])
            self.assertEqual(task["memberDispatchTenants"], ["tw-local-east", "tw-local-west"])
            self.assertEqual(config("shared-task")["services"]["base-im"], "base-im:10018")
            self.assertEqual(config("shared-operations")["services"]["shared-task"], "shared-task:10107")
            self.assertEqual(config("shared-member")["extra"]["allowedMemberValidationCallers"], ["shared-task", "shared-operations", "shared-project", "shared-calendar"])
            self.assertNotIn("processOwner", config("shared-project")["extra"])
            self.assertEqual(config("shared-project")["extra"]["fileInternalOrigin"], "http://object-store:9000")
            self.assertEqual(config("shared-project")["services"]["shared-task"], "shared-task:10107")
            ai = config("shared-ai")
            project = config("shared-project")
            self.assertEqual(ai["extra"]["boundCallers"], ["shared-studio", "shared-operations"])
            self.assertEqual(ai["extra"]["runFieldKeyFile"], "/run/secrets/ai-run-fields.json")
            self.assertEqual(ai["extra"]["projectServer"]["addr"], "0.0.0.0:15105")
            self.assertEqual(ai["services"]["shared-project"], "shared-project:10115")
            self.assertEqual(project["services"]["shared-ai"], "shared-ai:15105")
            for server, client, peer in [(ai["extra"]["projectServer"], project["extra"]["aiTLS"], "shared-ai"),
                                         (project["server"]["grpc"], ai["extra"]["projectTLS"], "shared-project")]:
                self.assertEqual(client["serverName"], peer)
                self.assertEqual(server["mtls"]["clientCAFile"], "/project-ai-tls/ca.pem")
                self.assertEqual(client["caFile"], "/project-ai-tls/ca.pem")
            self.assertEqual(config("shared-approval")["extra"]["officialTenantID"], "10000")
            self.assertNotIn("processOwner", config("shared-elearning")["extra"])
            self.assertNotIn("processOwner", config("shared-assessment")["extra"])
            keys = root / "extended/shared-assessment/fields.json"
            initial = keys.read_bytes()
            keyset = json.loads(initial)
            self.assertNotEqual(keyset["encryption"][keyset["active"]], keyset["index"])
            INIT_LOCAL.initialize_extended(root, ("shared-assessment",))
            self.assertEqual(initial, keys.read_bytes())
            self.assertGreaterEqual(len(config("shared-elearning")["extra"]["ticketKey"]), 32)
            profile = config("stat")
            self.assertEqual(profile["server"]["env"], "test")
            policy = profile["extra"]["engagement"]["policies"][0]
            self.assertEqual((policy["service"], policy["action"]), ("shared-elearning", "lesson-watch"))
            self.assertFalse(policy["allowAnonymous"])
            self.assertCountEqual(policy["allowedPrincipalAuthorities"], ["base-iam", "shared-member"])

    def test_source_services_resolve_approval_binding_without_an_owner(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            with patch.dict("os.environ", APPROVAL_PROCESS_OWNER="platform", ELEARNING_PROCESS_OWNER="school"):
                INIT_LOCAL.initialize_extended(root, ("shared-approval", "shared-studio", "shared-elearning"))
            studio = json.loads((root / "extended/shared-studio/config.yaml").read_text())
            self.assertNotIn("indexBucketURL", studio["extra"])
            compose = Path(__file__).with_name("compose.yaml").read_text()
            studio_spec = compose.split("\n  shared-studio:\n", 1)[1].split("\n  shared-content:\n", 1)[0]
            self.assertIn("shared-studio.storage.yaml:/etc/oipivot/studio/zz.storage.yaml", studio_spec)
            self.assertIn("knowledge-tls/shared-studio:/knowledge-tls:ro", studio_spec)
            self.assertNotIn("base-knowledge.storage.yaml:/etc/oipivot/knowledge/zz.storage.yaml", compose)
            self.assertNotIn("management/object-store.yaml:", compose)
            seed = json.loads((root / "extended/shared-approval/config.yaml").read_text())
            self.assertEqual(seed["extra"]["officialTenantID"], "platform")
            for service, field in (("shared-studio", "approvalOwner"), ("shared-elearning", "processOwner")):
                config = json.loads((root / "extended" / service / "config.yaml").read_text())
                self.assertNotIn(field, config["extra"])

    def test_elearning_owner_is_bound_at_first_setup(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            with patch.dict("os.environ", ELEARNING_OWNER_SERVICE="client-bff"):
                INIT_LOCAL.initialize_extended(root, ("shared-elearning",))
            INIT_LOCAL.initialize_extended(root, ("shared-elearning",))
            cfg = json.loads((root / "extended/shared-elearning/config.yaml").read_text())
            self.assertEqual(cfg["extra"]["ownerService"], "client-bff")

class ExtendedServicesUpgradeTest(unittest.TestCase):
    def test_fresh_initialize_extended_generates_all_device_and_shared_services(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            create_minimal_core_material(root)
            INIT_LOCAL.initialize_extended(root)
            check_material(root, True)

            seen_dbs = set()
            for name in EXTENDED_SERVICES:
                folder = root / "extended" / name
                self.assertTrue(folder.is_dir(), name)
                cfg = json.loads((folder / "config.yaml").read_text())
                if name == "crdt":
                    self.assertIn("https://localhost:8011", cfg["extra"]["crdt"]["allowedOrigins"])
                    self.assertFalse((folder / "setup.sql").exists())
                    continue

                self.assertEqual(len(cfg["data"]["secret"]), 32, name)
                dsn = cfg["data"]["database"]["source"]
                db_name = name.replace("-", "_")
                self.assertNotIn(db_name, seen_dbs)
                seen_dbs.add(db_name)
                self.assertIn(f"/{db_name}?parseTime=true", dsn)
                if name in ("shared-calendar", "shared-cart", "shared-promotion", "shared-aftersale", "shared-invoice", "shared-finance", "shared-catalog", "shared-fulfillment", "shared-inventory", "payment", "shared-trade"):
                    self.assertIn("loc=UTC", dsn)

                sql = (folder / "setup.sql").read_text()
                if name in ("shared-cart", "shared-promotion", "shared-aftersale", "shared-invoice", "shared-finance", "shared-catalog", "shared-fulfillment", "shared-inventory", "payment", "shared-trade"):
                    self.assertIn(f"CREATE DATABASE IF NOT EXISTS `{db_name}` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin;", sql)
                    for removed in ("sellerScopes", "tradeRoutes", "tradeFinanceScopes", "tradeLedgerScopes"):
                        self.assertNotIn(removed, cfg["extra"])
                else:
                    self.assertIn(f"CREATE DATABASE IF NOT EXISTS `{db_name}`;", sql)
                if name in PROJECT_EXTENDED_SERVICES:
                    self.assertEqual(cfg["extra"].get("project"), "oipivot-local", name)
                else:
                    self.assertNotIn("project", cfg["extra"], name)
                if name in REDIS_OVERRIDE_EXTENDED_SERVICES:
                    self.assertEqual(cfg["data"]["redis"], {"isSingle": True, "addr": "redis:6379"}, name)

            knowledge = json.loads((root / "extended/knowledge/config.yaml").read_text())
            self.assertCountEqual(knowledge["extra"]["runtimeCallers"], ["shared-ai", "shared-studio"])
            self.assertEqual(knowledge["server"]["grpc"]["mtls"]["clientCAFile"], "/knowledge-tls/ca.pem")
            self.assertEqual(knowledge["extra"]["runtimeTLS"]["certFile"], "/knowledge-tls/cert.pem")
            peers = ["base-knowledge", "base-workflow", "shared-ai", "shared-studio"]
            INIT_LOCAL.prepare_knowledge_tls(root)
            certificates = [root / "knowledge-tls" / name for name in peers]
            self.assertEqual(len({(p / "ca.pem").read_bytes() for p in certificates}), 1)
            self.assertEqual(len({(p / "key.pem").read_bytes() for p in certificates}), len(peers))
            compose = Path(__file__).with_name("compose.yaml").read_text()
            for service in peers:
                self.assertIn(f"/knowledge-tls/{service}:/knowledge-tls:ro", compose)
            for service in ["ai", "workflow", "studio"]:
                self.assertIn(f"source: knowledge-{service}, target: /etc/oipivot/{service}/zzz.knowledge.yaml", compose)
            self.assertNotIn("trustedPayloadReaders", compose)

            trade_cfg = json.loads((root / "extended/shared-trade/config.yaml").read_text())
            tls = trade_cfg["extra"]["commerceTLS"]
            self.assertEqual(tls["serverNames"], {"shared-catalog": "shared-catalog", "base-payment": "base-payment"})
            self.assertEqual(trade_cfg["workflow"]["hostPort"], "temporal:7233")
            commerce = root / "commerce-tls"
            client = commerce / "trade-client-tls"
            keys = {(client / "key.pem").read_bytes()}
            overlay = Path(__file__).with_name("compose.trade.yaml").read_text()
            self.assertIn("/commerce-tls/trade-client-tls:/trade:ro", compose)
            self.assertNotIn("payment-catalog", overlay)
            self.assertNotIn("/catalog-client", overlay)
            self.assertNotIn("base-payment:", overlay)
            self.assertEqual(tls["caFile"], "/trade/servers.pem")
            for peer in ("catalog-server-tls", "payment-server-tls"):
                self.assertIn(f"/commerce-tls/{peer}:", compose)
                self.assertIn((commerce / peer / "ca.pem").read_bytes(), (client / "servers.pem").read_bytes())
                keys.add((commerce / peer / "key.pem").read_bytes())
                self.assertFalse((commerce / peer / "ca.key").exists())
            self.assertEqual(len(keys), 3)
            self.assertFalse((commerce / "payment-client-tls").exists())
            device_cfg = json.loads((root / "extended/device/config.yaml").read_text())
            self.assertEqual(device_cfg["extra"]["callers"], ["shared-facility"])
            ai_cfg = json.loads((root / "extended/shared-ai/config.yaml").read_text())
            self.assertEqual(ai_cfg["extra"]["publicBaseURL"], "https://localhost:8011")
            self.assertNotIn("privateTargets", ai_cfg["extra"])
            self.assertEqual(ai_cfg["extra"]["officialTenantID"], "1000")
            self.assertEqual(ai_cfg["extra"]["baseStaticAddr"], "base-static:10004")
            self.assertIn("http://object-store:9000/platform-files", ai_cfg["extra"]["trustedAttachmentURLPrefixes"])
            fac_cfg = json.loads((root / "extended/shared-facility/config.yaml").read_text())
            self.assertEqual(fac_cfg["extra"]["sharedAIAddr"], "shared-ai:10105")
            res_cfg = json.loads((root / "extended/shared-resource/config.yaml").read_text())
            self.assertIn("object-store", res_cfg["extra"]["trustedStorageHosts"])
            self.assertEqual(res_cfg["extra"]["noteWebSocketURL"], "wss://localhost:8011/api/base/crdt/portal/ws")

    def test_incremental_upgrade_preserves_legacy_credentials_with_existing_volumes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            create_minimal_core_material(root)
            INIT_LOCAL.initialize_extended(root, extended_services=LEGACY_EXTENDED_SERVICES)

            # 模拟 Batch 1 之前的存量自动生成配置（带顶层 extra.project）与用户自定义 YAML。
            legacy_im = root / "extended/im/config.yaml"
            im_payload = json.loads(legacy_im.read_text())
            im_payload["extra"]["project"] = "oipivot-local"
            im_secret = im_payload["data"]["secret"]
            legacy_im.write_text(json.dumps(im_payload))
            legacy_im.chmod(0o444)

            custom_ontology = root / "extended/ontology/config.yaml"
            custom_yaml = "extra:\n  ontologyHTTPOrigins: {}\n"
            custom_ontology.write_text(custom_yaml)

            # 存量有卷部署在增量补齐新扩展服务前不应因新增目录尚未创建而中断。
            check_material(root, True)
            INIT_LOCAL.initialize_extended(root)
            check_material(root, True)

            upgraded_im = json.loads(legacy_im.read_text())
            self.assertEqual(upgraded_im["data"]["secret"], im_secret)
            self.assertNotIn("project", upgraded_im["extra"])
            self.assertEqual(stat.S_IMODE(legacy_im.stat().st_mode), 0o444)
            self.assertEqual(custom_ontology.read_text(), custom_yaml)

            for added in ("device", "shared-ai", "shared-approval", "shared-assessment", "shared-calendar", "shared-cart", "shared-promotion", "shared-aftersale", "shared-invoice", "shared-finance", "shared-catalog", "shared-comment",
                          "shared-content", "shared-elearning", "shared-facility", "shared-frontend", "shared-fulfillment", "shared-inventory", "shared-member", "shared-operations",
                          "payment", "shared-project", "shared-resource", "shared-studio", "shared-task", "shared-trade"):
                self.assertTrue((root / "extended" / added / "config.yaml").is_file(), added)

            # 已初始化扩展目录内的关键文件若损坏或缺失，有卷启动仍须阻断。
            (root / "extended/shared-ai/config.yaml").write_text("")
            with self.assertRaises(SystemExit):
                check_material(root, True)

            # 核心凭据丢失而仅剩空目录时，有卷检查必须立即阻断。
            with tempfile.TemporaryDirectory() as empty_dir:
                with self.assertRaises(SystemExit):
                    check_material(Path(empty_dir), True)


class LocalDomainTest(unittest.TestCase):
    def test_alipay_authorization_is_a_separate_get(self):
        web = Path(__file__).parent.parent / "tenant-web"
        prefix = "/api/base/payment/callback/"
        authorize = prefix + "alipay/authorize[?][^#[:space:]]{1,4096}$"
        for name in ("nginx.conf.template", "site.local.conf"):
            with self.subTest(name=name):
                source = (web / name).read_text()
                server, block = source.split(f"location {prefix} {{")
                block = block.split("\n    }", 1)[0]
                if name == "nginx.conf.template":
                    rules = server.split('map "$request_method:$request_uri" $payment_callback_allowed {')[1].split("\n}", 1)[0]
                    self.assertIn("default 0;", rules)
                    self.assertIn(f'"~^GET:{authorize}" 1;', server)
                    patterns = [re.compile(rule.replace("[:space:]", r"\s")) for rule in re.findall(r'"~(.+)" 1;', rules)]
                    self.assertEqual(len(patterns), 2)
                    for method, uri, allowed in [
                        ("GET", "alipay/authorize?state=abc&app_auth_code=def", True),
                        ("GET", "alipay/authorize", False), ("GET", "alipay/authorize/?state=abc", False),
                        ("HEAD", "alipay/authorize?state=abc", False), ("POST", "alipay/authorize?state=abc", False),
                        ("GET", "alipay/revoke", False), ("POST", "alipay/revoke", True),
                        ("POST", "wechat/partner-applyment", True), ("POST", "channel/1", True),
                        ("GET", "channel/1", False), ("POST", "unlisted", False),
                    ]:
                        self.assertEqual(any(p.fullmatch(method + ":" + prefix + uri) for p in patterns), allowed, uri)
                    self.assertIn("if ($payment_callback_allowed = 0) { return 404; }", block)
                else:
                    self.assertIn("if ($request_method != GET) { return 404; }", block)
                    self.assertIn(f'if ($request_uri !~ "^{authorize}") {{ return 404; }}', block)
                    self.assertIn("proxy_pass_request_body off;", block)
                self.assertIn("set $service base-payment:12023;", block)
                self.assertIn("proxy_pass http://$service;", block)
                self.assertIn("proxy_pass_request_headers off;", server)
                self.assertIn("proxy_set_header ", block)
                self.assertNotRegex(block.lower(), r"authorization|x-md-global-|cookie|referer|proxy_pass_request_headers on")
                self.assertIn("access_log off;", server)
                self.assertIn("error_log /dev/stderr crit;", block)
                self.assertIn("add_header Referrer-Policy no-referrer always;", server)
                self.assertIn("add_header Cache-Control no-store always;", server)

    def test_employee_case_routes_preserve_tenant_realm_and_language(self):
        template = (Path(__file__).parent.parent / "tenant-web/nginx.conf.template").read_text()
        for header in ("$http_x_md_global_tenantid", "$http_x_md_global_realm", "$http_accept_language"):
            paths = [line.split()[0][1:] for line in template.splitlines()
                     if line.strip().startswith("~^/api/shared/") and line.endswith(" " + header + ";")]
            for service in ("aftersale", "invoice"):
                for side in ("purchase", "sales"):
                    uri = f"/api/shared/{service}/manage/plus/{side}/list"
                    self.assertTrue(any(re.match(p, uri) for p in paths), (header, uri))

    def test_finance_uses_separate_clients_and_preserves_certificates(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            INIT_LOCAL.initialize_extended(root, ("shared-finance",))
            config = json.loads((root / "extended/shared-finance/config.yaml").read_text())
            self.assertEqual(config["workflow"]["hostPort"], "temporal:7233")
            self.assertEqual(len(config["data"]["secret"]), 32)
            self.assertNotIn("financeReader", config["extra"])
            clients = {}
            for name in ("trade", "invoice", "payment", "catalog", "fulfillment"):
                path = root / "commerce-tls" if name in ("catalog", "payment") else root
                client = path / ("finance-client-tls" if name == "catalog" else name + "-finance-tls")
                server = path / (name + "-server-tls")
                cert = client / "cert.pem"
                san = subprocess.check_output(["openssl", "x509", "-in", cert, "-noout", "-ext", "subjectAltName"], text=True)
                self.assertIn("URI:spiffe://oipivot.local/service/shared-finance", san)
                for ca, leaf in ((server / "clients.pem", cert), (client / (name + "-ca.pem"), server / "cert.pem")):
                    subprocess.run(["openssl", "verify", "-CAfile", ca, leaf], check=True, capture_output=True)
                clients[cert] = cert.read_bytes()
            self.assertEqual(len(set(clients.values())), 5)
            INIT_LOCAL.initialize_extended(root, ("shared-invoice", "shared-trade", "shared-fulfillment", "payment"))
            for cert, prior in clients.items():
                self.assertEqual(cert.read_bytes(), prior)

    def test_domain_file_proxy_matches_storage_limits(self):
        # 上传直连存储，域名入口和内层网关应使用同一上限，普通页面保留自己的限制。
        here = Path(__file__).parent
        for path in (here / "nginx.conf", here.parent / "tenant-web/domain.conf.template"):
            with self.subTest(path=path.name):
                block = path.read_text().split("location ^~ /platform-files/ {", 1)[1].split("}", 1)[0]
                self.assertIn("client_max_body_size 8g;", block)
                self.assertIn("proxy_request_buffering off;", block)

    def test_domain_rejects_urls_and_invalid_host_labels(self):
        for name in ("https://localhost", "a..test", "*.example.test", "abc-.test", "x." + "a" * 64):
            with self.subTest(name=name), self.assertRaises(SystemExit):
                domain.domain_names(name)

    def test_domain_overrides_keep_custom_origins_and_original_settings(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for service, extra in [
                ("crdt", {"crdt": {"allowedOrigins": ["https://staff.example.test"]}}),
                ("shared-ai", {"trustedAttachmentURLPrefixes": ["http://object-store:9000/platform-files"]}),
                ("shared-resource", {"trustedStorageHosts": ["object-store"]}),
            ]:
                path = root / "extended" / service / "config.yaml"
                path.parent.mkdir(parents=True)
                path.write_text(json.dumps({"extra": extra, "data": {"secret": "fixture"}}))
            with patch.object(domain, "ensure_hosts"), patch.object(domain, "ensure_cert"):
                domain.configure(root, "local.example.test")
                domain.configure(root, "local.example.test")
            output = root / "domains/local.example.test"
            self.assertEqual(json.loads((output / "project.yaml").read_text())["extra"]["filePublicOrigin"],
                             "https://platform.local.example.test")
            for path in output.glob("*.yaml"):
                self.assertNotIn("data", json.loads(path.read_text()))
            crdt = json.loads((output / "crdt.yaml").read_text())["extra"]["crdt"]
            self.assertEqual(crdt["allowedOrigins"], ["https://staff.example.test", "https://local.example.test",
                                                      "https://platform.local.example.test"])
            self.assertEqual(json.loads((output / "resource.yaml").read_text())["extra"]["noteWebSocketURL"],
                             "wss://local.example.test/api/base/crdt/portal/ws")
            self.assertNotIn("local.example.test", (root / "extended/crdt/config.yaml").read_text())


if __name__ == "__main__":
    unittest.main()
