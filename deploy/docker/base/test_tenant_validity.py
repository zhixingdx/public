"""租户有效期编排回归。使用 Docker Compose、PyYAML、OpenSSL，不启动容器或读取业务密钥。"""
import base64
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import yaml


BASE = Path(__file__).resolve().parent
ISSUERS = yaml.safe_load((BASE / "tenant-validity/subscription.yaml").read_text())["tenantValidity"]["allowedIssuers"]


def render(mode, *targets, extended=True, purchase="false", pickup="false", cart="", accounts="", promotion="", member_accounts=""):
    # 使用与 start.sh 相同的模式选择，覆盖 .env、无参、按需启动和完整部署。
    env = dict(os.environ, OIPIVOT_PROJECT="test-stack" if mode == "header" else "",
               TENANT_VALIDITY_MODE=mode, OIPIVOT_SUBSCRIPTION_PURCHASE=purchase,
               OIPIVOT_PICKUP_FULFILLMENT=pickup, OIPIVOT_CART_PROFILE=cart, OIPIVOT_CART_ACCOUNTS_ADDR=accounts,
               OIPIVOT_PROMOTION_PROFILE=promotion, OIPIVOT_PROMOTION_ACCOUNTS_ADDR=member_accounts)
    cmd = """
    compose=(docker compose --env-file .env.example -f compose.yaml -f ../tenant-web/compose.yaml)
    source domain.sh
    configure_tenant_validity .
    if [[ "$1" == True ]]; then compose+=(--profile extended); fi
    shift
    "${compose[@]}" config --no-env-resolution --format json "$@"
    """
    return json.loads(subprocess.check_output(
        ["bash", "-euc", cmd, "fixture", str(extended), *targets], cwd=BASE, env=env))


class TenantValidityTest(unittest.TestCase):
    def test_payment_requires_mtls_with_or_without_trade(self):
        for mode in ("local", "header"):
            for target, purchase in (("base-payment", "false"), ("shared-trade", "false"), ("shared-trade", "true")):
                with self.subTest(mode=mode, target=target, purchase=purchase):
                    spec = render(mode, target, purchase=purchase)
                    services = spec["services"]
                    payment = services["base-payment"]
                    self.assertEqual(payment["environment"]["OIPIVOT_REQUIRE_GRPC_MTLS"], "true")
                    self.assertFalse(set(payment["depends_on"]).intersection({"shared-catalog", "shared-trade"}))
                    self.assertTrue({"base-iam", "platform-base-iam"} <= set(payment["depends_on"]))
                    if target == "base-payment":
                        self.assertNotIn("shared-catalog", services)
                        self.assertNotIn("shared-trade", services)
                    mounts = {v["target"]: v for v in payment["volumes"]}
                    server = mounts["/trade-server"]
                    self.assertTrue(server["read_only"])
                    self.assertEqual(Path(server["source"]).parts[-2:], ("commerce-tls", "payment-server-tls"))
                    self.assertNotIn("/catalog-client", mounts)
                    config = mounts["/etc/oipivot/payment/zz.trade.yaml"]
                    self.assertTrue(config["read_only"])
                    tls = yaml.safe_load(Path(config["source"]).read_text())["server"]["grpc"]["mtls"]
                    self.assertEqual(tls, {"certFile": "/trade-server/cert.pem", "keyFile": "/trade-server/key.pem",
                                           "clientCAFile": "/trade-server/clients.pem"})

    def test_subscription_purchase_isolated_mtls(self):
        self.assertNotIn("subscription-server", render("local", "shared-trade")["configs"])
        for mode in ("local", "header"):
            spec = render(mode, "shared-trade", purchase="true")
            services = spec["services"]
            self.assertNotIn("ports", services["base-subscription"])
            for svc in ("shared-catalog", "base-payment", "shared-fulfillment"):
                self.assertEqual(services[svc]["environment"]["OIPIVOT_REQUIRE_GRPC_MTLS"], "true")
            mounts = {name: mount for name, svc in services.items() for mount in svc.get("volumes", [])
                      if mount["target"] == "/subscription"}
            self.assertEqual(set(mounts), {"base-subscription", "shared-catalog", "shared-trade", "shared-fulfillment"})
            for name, mount in mounts.items():
                peer = "server" if name == "base-subscription" else name.removeprefix("shared-")
                self.assertEqual(Path(mount["source"]).name, f"subscription-{peer}-tls")
                self.assertTrue(mount["read_only"])
            server = yaml.safe_load(spec["configs"]["subscription-server"]["content"])["extra"]["commerce"]
            self.assertIs(server["enabled"], True)
            self.assertEqual(server["addr"], "0.0.0.0:13011")
            self.assertEqual(server["mtls"]["clientCAFile"], "/subscription/ca.pem")
            client = yaml.safe_load(spec["configs"]["subscription-client"]["content"])
            self.assertIs(client["extra"]["subscriptionPurchase"], True)
            self.assertEqual(client["services"], {"base-subscription-commerce": "base-subscription:13011"})
        with self.assertRaises(subprocess.CalledProcessError):
            render("disabled", "shared-trade", purchase="true")
        with self.assertRaises(subprocess.CalledProcessError):
            render("local", "shared-trade", purchase="yes")

    def test_eval_worker_config_for_existing_ai(self):
        # 二次初始化会保留已存在的 shared-ai 配置。随证书挂载提供所需地址，无须重建数据卷。
        spec = render("local", "shared-ai")
        service = spec["services"]["shared-ai"]
        files = {f["source"]: f["target"] for f in service["configs"]}
        self.assertEqual(files["eval-ai"], "/etc/oipivot/ai/zzz.eval.yaml")
        overlay = yaml.safe_load(spec["configs"]["eval-ai"]["content"])
        self.assertEqual(overlay["workflow"], {"hostPort": "temporal:7233", "namespace": "default"})
        self.assertEqual(overlay["services"]["base-eval"], "base-eval:10022")
        self.assertEqual(overlay["extra"]["evalTLS"]["serverName"], "base-eval")
        self.assertIn("temporal", service["depends_on"])
        self.assertIn("base-eval", service["depends_on"])

    def test_compose(self):
        self.assertIn("base-iam", ISSUERS)
        self.assertIn("base-audit", ISSUERS)
        self.assertNotIn("base-tenant", ISSUERS)
        self.assertIn("base-payment", ISSUERS)
        self.assertNotIn("platform-base-iam", ISSUERS)
        self.assertNotIn("shared-comment", ISSUERS)
        self.assertNotIn("shared-fulfillment", ISSUERS)
        for mode in ("disabled", "local", "header"):
            spec = render(mode)
            configs = spec["configs"]
            common = yaml.safe_load(configs["oipivot-project"]["content"])
            self.assertEqual(common, {"project": "test-stack" if mode == "header" else "oipivot-local"})
            expected = ({"tenantValidity": {"disabled": True}} if mode == "disabled"
                        else {"services": {"base-subscription": "base-subscription:10011"}})
            self.assertEqual(yaml.safe_load(Path(configs["tenant-validity"]["file"]).read_text()), expected)
            services = spec["services"]
            self.assertEqual("base-subscription" in services, mode != "disabled")
            self.assertEqual(services["tenant-web"]["environment"]["TENANT_VALIDITY_MODE"], mode)
            self.assertEqual(set(ISSUERS).difference(services), {"shared-cart", "shared-promotion"})
            for name, svc in services.items():
                if not name.startswith(("base-", "shared-", "platform-base-")):
                    continue
                with self.subTest(mode=mode, service=name):
                    self.assertEqual(svc["labels"]["com.oipivot.project"], common["project"])
                    self.assertEqual(svc["labels"]["com.oipivot.tenant-validity"], mode)
                    slug = name.removeprefix("platform-").split("-", 1)[1]
                    root = f"/etc/oipivot/{slug}"
                    files = {v["source"]: v["target"] for v in svc["configs"]}
                    self.assertEqual(files["oipivot-project"], f"{root}/zzz.project.yaml")
                    self.assertEqual("tenant-validity" in files, name in ISSUERS)
                    if name in ISSUERS:
                        self.assertEqual(files["tenant-validity"], f"{root}/zzzz.validity.yaml")
                    signer = name == "base-subscription"
                    mounts = {v["target"]: v for v in svc["volumes"]}
                    if signer or name == "platform-base-iam":
                        policy = mounts[f"{root}/zzzz.validity.yaml"]
                        self.assertTrue(policy["read_only"])
                        expected = {"allowedIssuers": ISSUERS} if signer else {"disabled": True}
                        self.assertEqual(yaml.safe_load(Path(policy["source"]).read_text())["tenantValidity"], expected)
                    jwt = mode == "header" and (signer or name in ISSUERS)
                    self.assertEqual("/run/tenant-validity.pem" in mounts, jwt)
                    self.assertEqual(f"{root}/zzzzz.validity.jwt.yaml" in mounts, jwt)
                    if jwt:
                        cred = mounts["/run/tenant-validity.pem"]
                        self.assertTrue(cred["read_only"])
                        self.assertFalse(cred["bind"]["create_host_path"])
                        self.assertEqual(Path(cred["source"]).name, "signer.pem" if signer else "verifier.pem")
                        path = mounts[f"{root}/zzzzz.validity.jwt.yaml"]["source"]
                        policy = yaml.safe_load(Path(path).read_text())["tenantValidity"]
                        self.assertEqual(policy["key"], "file:///run/tenant-validity.pem")
                        self.assertEqual(policy.get("mode"), None if signer else "header")

    def test_cart_requires_account_authority_and_both_client_credentials(self):
        self.assertIn("shared-cart", ISSUERS)
        self.assertNotIn("shared-cart", render("local")["services"])
        self.assertNotIn("shared-cart", render("local", "shared-trade")["services"])
        endpoint = "account-authority:10012"
        for mode, profile, target in (("disabled", "extended", endpoint), ("local", "true", endpoint),
                                      ("local", "extended", ""), ("local", "extended", "http://example:10012"),
                                      ("local", "extended", "example:65536")):
            with self.assertRaises(subprocess.CalledProcessError):
                render(mode, cart=profile, accounts=target)
        for mode in ("local", "header"):
            spec = render(mode, "shared-cart", cart="extended", accounts=endpoint)
            self.assertNotIn("shared-trade", spec["services"])
            cart = spec["services"]["shared-cart"]
            self.assertNotIn("ports", cart)
            self.assertEqual(set(cart["depends_on"]), {"mysql", "redis", "base-audit", "base-tenant", "base-iam",
                                                       "shared-catalog", "shared-member", "base-subscription", "temporal"})
            self.assertEqual(cart["depends_on"]["temporal"]["condition"], "service_healthy")
            files = {v["source"]: v["target"] for v in cart["configs"]}
            self.assertEqual(files["oipivot-project"], "/etc/oipivot/cart/zzz.project.yaml")
            self.assertEqual(files["tenant-validity"], "/etc/oipivot/cart/zzzz.validity.yaml")
            self.assertEqual(files["cart-client"], "/etc/oipivot/cart/zzz.client.yaml")
            self.assertEqual(files["cart-server"], "/etc/oipivot/cart/zzz.server.yaml")
            self.assertEqual(cart["environment"]["OIPIVOT_REQUIRE_GRPC_MTLS"], "true")
            grpc = yaml.safe_load(spec["configs"]["cart-server"]["content"])["server"]["grpc"]
            self.assertEqual(grpc, {
                "addr": "0.0.0.0:10120", "timeout": "10s",
                "mtls": {"certFile": "/cart-server/cert.pem", "keyFile": "/cart-server/key.pem",
                         "clientCAFile": "/cart-server/ca.pem"},
            })
            cfg = yaml.safe_load(spec["configs"]["cart-client"]["content"])
            self.assertEqual(cfg["services"]["base-audit-accounts"], endpoint)
            self.assertEqual(cfg["extra"]["accountTLS"]["serverNames"], {"base-audit": "base-audit"})
            self.assertEqual(cfg["extra"]["catalogTLS"]["serverNames"], {"shared-catalog": "shared-catalog"})
            mounts = {v["target"]: v for v in cart["volumes"]}
            self.assertTrue(all(v["read_only"] for v in mounts.values()))
            self.assertEqual(Path(mounts["/catalog-client"]["source"]).name, "cart-client-tls")
            self.assertEqual(Path(mounts["/cart-server"]["source"]).name, "cart-server-tls")
            self.assertNotIn("cart-trade-tls", str(spec["services"]))
            for key in ("certFile", "keyFile", "caFile"):
                path = cfg["extra"]["accountTLS"][key]
                self.assertEqual(Path(mounts[path]["source"]).parent.name, "cart-account-tls")
                self.assertFalse(mounts[path]["bind"]["create_host_path"])
            self.assertEqual("/run/tenant-validity.pem" in mounts, mode == "header")
            self.assertEqual("/etc/oipivot/cart/zzzzz.validity.jwt.yaml" in mounts, mode == "header")

    def test_trade_uses_separate_checkout_credentials_only_for_enabled_services(self):
        for cart, promo in (("", ""), ("extended", ""), ("", "extended"), ("extended", "extended")):
            spec = render("local", "shared-trade", cart=cart, accounts="cart-accounts:10012",
                          promotion=promo, member_accounts="promotion-accounts:10012")
            trade = spec["services"]["shared-trade"]
            mounts = {v["target"]: v for v in trade["volumes"]}
            config = {v["source"]: v["target"] for v in trade["configs"]}
            for name, on, port in (("cart", cart, 10120), ("promotion", promo, 10121)):
                directory, source, service = f"/{name}-client", f"trade-{name}", f"shared-{name}"
                self.assertEqual(source in config, bool(on))
                self.assertEqual(directory in mounts, bool(on))
                self.assertNotIn(service, trade["depends_on"])
                if on:
                    self.assertTrue(mounts[directory]["read_only"])
                    self.assertFalse(mounts[directory]["bind"]["create_host_path"])
                    self.assertTrue(mounts[directory]["source"].endswith(f"/{name}-trade-tls"))
                    self.assertEqual(config[source], f"/etc/oipivot/trade/zzz.{name}.yaml")
                    payload = yaml.safe_load(spec["configs"][source]["content"])
                    self.assertEqual(payload["services"], {service: f"{service}:{port}"})
                    self.assertEqual(payload["extra"][name + "TLS"], {
                        "certFile": directory + "/cert.pem", "keyFile": directory + "/key.pem",
                        "caFile": directory + "/ca.pem", "serverNames": {service: service}})

    def test_promotion_requires_account_authority_and_both_client_credentials(self):
        self.assertIn("shared-promotion", ISSUERS)
        self.assertNotIn("shared-promotion", render("local")["services"])
        self.assertNotIn("shared-promotion", render("local", "shared-trade")["services"])
        endpoint = "account-authority:10012"
        for mode, profile, target in (("disabled", "extended", endpoint), ("local", "true", endpoint),
                                      ("local", "extended", ""), ("local", "extended", "http://example:10012"),
                                      ("local", "extended", "example:65536")):
            with self.assertRaises(subprocess.CalledProcessError):
                render(mode, promotion=profile, member_accounts=target)
        for mode in ("local", "header"):
            spec = render(mode, "shared-promotion", promotion="extended", member_accounts=endpoint)
            self.assertNotIn("shared-trade", spec["services"])
            promotion = spec["services"]["shared-promotion"]
            self.assertNotIn("ports", promotion)
            self.assertEqual(set(promotion["depends_on"]), {"mysql", "redis", "base-audit", "base-tenant", "base-iam",
                                                       "shared-catalog", "shared-member", "base-subscription", "temporal"})
            self.assertEqual(promotion["depends_on"]["temporal"]["condition"], "service_healthy")
            files = {v["source"]: v["target"] for v in promotion["configs"]}
            self.assertEqual(files["oipivot-project"], "/etc/oipivot/promotion/zzz.project.yaml")
            self.assertEqual(files["tenant-validity"], "/etc/oipivot/promotion/zzzz.validity.yaml")
            self.assertEqual(files["promotion-client"], "/etc/oipivot/promotion/zzz.client.yaml")
            self.assertEqual(files["promotion-server"], "/etc/oipivot/promotion/zzz.server.yaml")
            self.assertEqual(promotion["environment"]["OIPIVOT_REQUIRE_GRPC_MTLS"], "true")
            grpc = yaml.safe_load(spec["configs"]["promotion-server"]["content"])["server"]["grpc"]
            self.assertEqual(grpc, {
                "addr": "0.0.0.0:10121", "timeout": "15s",
                "mtls": {"certFile": "/promotion-server/cert.pem", "keyFile": "/promotion-server/key.pem",
                         "clientCAFile": "/promotion-server/ca.pem"},
            })
            cfg = yaml.safe_load(spec["configs"]["promotion-client"]["content"])
            self.assertEqual(cfg["services"]["base-audit-accounts"], endpoint)
            self.assertEqual(cfg["extra"]["accountTLS"]["serverNames"], {"base-audit": "base-audit"})
            self.assertEqual(cfg["extra"]["commerceTLS"]["serverNames"], {"shared-catalog": "shared-catalog"})
            mounts = {v["target"]: v for v in promotion["volumes"]}
            self.assertTrue(all(v["read_only"] for v in mounts.values()))
            self.assertEqual(Path(mounts["/catalog-client"]["source"]).name, "promotion-client-tls")
            self.assertEqual(Path(mounts["/promotion-server"]["source"]).name, "promotion-server-tls")
            self.assertNotIn("promotion-trade-tls", str(spec["services"]))
            for key in ("certFile", "keyFile", "caFile"):
                path = cfg["extra"]["accountTLS"][key]
                self.assertEqual(Path(mounts[path]["source"]).parent.name, "promotion-account-tls")
                self.assertFalse(mounts[path]["bind"]["create_host_path"])
            self.assertEqual("/run/tenant-validity.pem" in mounts, mode == "header")
            self.assertEqual("/etc/oipivot/promotion/zzzzz.validity.jwt.yaml" in mounts, mode == "header")

    def test_inventory_manage_and_catalog_client(self):
        self.assertIn("shared-inventory", ISSUERS)
        for purchase in ("true", "false"):
            spec = render("local", "shared-inventory", purchase=purchase)
            svc = spec["services"]["shared-inventory"]
            self.assertNotIn("ports", svc)
            self.assertEqual(set(svc["depends_on"]), {"mysql", "base-audit", "base-static", "base-tenant", "base-iam", "shared-catalog"})
            self.assertEqual(spec["services"]["shared-catalog"]["environment"]["OIPIVOT_REQUIRE_GRPC_MTLS"], "true")
            server = yaml.safe_load(spec["configs"]["catalog-server"]["content"])
            self.assertEqual(server["server"]["grpc"]["mtls"]["clientCAFile"], "/catalog/clients.pem")
            client = yaml.safe_load(spec["configs"]["inventory-client"]["content"])
            self.assertEqual(client["services"], {"shared-catalog": "shared-catalog:10116", "base-static": "base-static:10004"})
            self.assertEqual(client["extra"]["commerceTLS"]["serverNames"], {"shared-catalog": "shared-catalog"})
            self.assertEqual(client["extra"]["commerceTLS"]["caFile"], "/inventory/catalog-ca.pem")
            client_mount, = [v for v in svc["volumes"] if v["target"] == "/inventory"]
            self.assertTrue(client_mount["read_only"])
            self.assertEqual(Path(client_mount["source"]).name, "inventory-client-tls")
            self.assertEqual(svc["environment"]["OIPIVOT_REQUIRE_GRPC_MTLS"], "true")
            self.assertIn("inventory-server", [c["source"] for c in svc["configs"]])
            listener = yaml.safe_load(spec["configs"]["inventory-server"]["content"])["server"]["grpc"]
            self.assertEqual(listener["addr"], "0.0.0.0:10119")
            self.assertEqual(listener["timeout"], "10s")
            self.assertEqual(listener["mtls"], {"certFile": "/stock-server/cert.pem", "keyFile": "/stock-server/key.pem",
                                                "clientCAFile": "/stock-server/clients.pem"})
            server_mount, = [v for v in svc["volumes"] if v["target"] == "/stock-server"]
            self.assertTrue(server_mount["read_only"])
            self.assertEqual(Path(server_mount["source"]).name, "inventory-server-tls")
            for identity in ("inventory-trade-tls", "inventory-fulfillment-tls"):
                self.assertNotIn(identity, [Path(v["source"]).name for v in svc["volumes"]])

    def test_fulfillment_workbench(self):
        spec = render("local", "shared-trade")
        service = spec["services"]["shared-fulfillment"]
        self.assertNotIn("ports", service)
        self.assertEqual({"mysql", "base-audit", "base-iam", "base-tenant", "shared-catalog"}, set(service["depends_on"]))
        files = {c["source"] for c in service["configs"]}
        self.assertEqual(files, {"oipivot-project", "fulfillment-server", "fulfillment-workbench"})
        cfg = yaml.safe_load(spec["configs"]["fulfillment-workbench"]["content"])
        self.assertEqual(cfg["server"]["httpManage"]["addr"], "0.0.0.0:11118")
        self.assertEqual(cfg["manageAuth"], {"type": "iam", "addr": "base-iam:10006"})
        self.assertEqual(cfg["services"], {"base-tenant": "base-tenant:10017", "shared-catalog": "shared-catalog:10116"})
        tls = cfg["extra"]["commerceTLS"]
        self.assertEqual(tls["serverNames"], {"shared-catalog": "shared-catalog"})
        self.assertEqual(tls["caFile"], "/catalog-client/catalog-ca.pem")
        client, = [v for v in service["volumes"] if v["target"] == "/catalog-client"]
        self.assertTrue(client["read_only"])
        self.assertEqual(Path(client["source"]).parts[-2:], ("commerce-tls", "fulfillment-client-tls"))

    def test_pickup_inventory_is_opt_in(self):
        for mode, purchase in (("local", "false"), ("header", "true")):
            off = render(mode, "shared-fulfillment", "shared-trade", purchase=purchase)
            self.assertNotIn("trade-inventory", off["configs"])
            self.assertNotIn("fulfillment-inventory", off["configs"])
            service = off["services"]["shared-fulfillment"]
            self.assertNotIn("shared-inventory", service["depends_on"])
            self.assertNotIn("/stock-client", {v["target"] for v in service["volumes"]})
            spec = render(mode, "shared-fulfillment", "shared-trade", pickup="true", purchase=purchase)
            service = spec["services"]["shared-fulfillment"]
            self.assertIn("shared-inventory", service["depends_on"])
            self.assertNotIn("ports", spec["services"]["shared-inventory"])
            client, = [v for v in service["volumes"] if v["target"] == "/stock-client"]
            self.assertEqual(Path(client["source"]).name, "inventory-fulfillment-tls")
            self.assertTrue(client["read_only"])
            files = {c["source"]: c["target"] for c in service["configs"]}
            self.assertEqual(files["fulfillment-inventory"], "/etc/oipivot/fulfillment/zzz.pickup.yaml")
            self.assertIn("fulfillment-workbench", files)
            self.assertEqual("subscription-client" in files, purchase == "true")
            trade = spec["services"]["shared-trade"]
            self.assertIn("shared-inventory", trade["depends_on"])
            trade_client, = [v for v in trade["volumes"] if v["target"] == "/stock-client"]
            self.assertEqual(Path(trade_client["source"]).name, "inventory-trade-tls")
            self.assertTrue(trade_client["read_only"])
            trade_cfg = yaml.safe_load(spec["configs"]["trade-inventory"]["content"])
            self.assertEqual(trade_cfg["extra"]["inventoryTLS"]["caFile"], "/stock-client/ca.pem")
            self.assertEqual(trade_cfg["services"], {"shared-inventory": "shared-inventory:10119"})
            cfg = yaml.safe_load(spec["configs"]["fulfillment-inventory"]["content"])
            self.assertEqual(cfg["services"], {"shared-inventory": "shared-inventory:10119"})
            self.assertIs(cfg["extra"]["pickupFulfillment"], True)
            self.assertEqual(cfg["extra"]["inventoryTLS"], {
                "certFile": "/stock-client/cert.pem", "keyFile": "/stock-client/key.pem",
                "caFile": "/stock-client/inventory-ca.pem", "serverNames": {"shared-inventory": "shared-inventory"},
            })
        with self.assertRaises(subprocess.CalledProcessError):
            render("local", "shared-fulfillment", pickup="yes")

    def test_fulfillment_private_grpc(self):
        spec = render("local", "shared-trade")
        services = spec["services"]
        trade = services["shared-trade"]
        self.assertIn("shared-fulfillment", trade["depends_on"])
        fulfillment = services["shared-fulfillment"]
        self.assertNotIn("ports", fulfillment)
        self.assertNotIn("base-subscription", fulfillment["depends_on"])
        self.assertEqual(fulfillment["environment"]["OIPIVOT_REQUIRE_GRPC_MTLS"], "true")
        for service, role, folder in ((trade, "client", "trade"), (fulfillment, "server", "fulfillment")):
            mount, = [v for v in service["volumes"] if v["target"] == "/fulfillment"]
            self.assertTrue(mount["read_only"])
            self.assertEqual(Path(mount["source"]).name, f"fulfillment-{role}-tls")
            paths = {c["source"]: c["target"] for c in service["configs"]}
            self.assertEqual(paths[f"fulfillment-{role}"], f"/etc/oipivot/{folder}/zzz.fulfillment.yaml")
        server = yaml.safe_load(spec["configs"]["fulfillment-server"]["content"])
        self.assertEqual(server["server"]["grpc"]["mtls"]["clientCAFile"], "/fulfillment/clients.pem")
        self.assertNotIn("financeReader", yaml.safe_load(spec["configs"]["fulfillment-workbench"]["content"])["extra"])
        client = yaml.safe_load(spec["configs"]["fulfillment-client"]["content"])
        self.assertEqual(client["extra"]["fulfillmentTLS"]["serverNames"], {"shared-fulfillment": "shared-fulfillment"})

    def test_dependency_graph(self):
        for targets in ((), ("tenant-web",), ("base-iam",), ("shared-task",)):
            extended = targets == ("shared-task",)
            active = render("", *targets, extended=extended)["services"]
            lite = render("disabled", *targets, extended=extended)["services"]
            self.assertIn("base-subscription", active)
            self.assertNotIn("base-subscription", lite)
            for name, service in lite.items():
                deps = set(active[name].get("depends_on", {})) - {"base-subscription"}
                self.assertEqual(deps, set(service.get("depends_on", {})), name)
        services = render("local", cart="extended", accounts="account-authority:10012",
                          promotion="extended", member_accounts="account-authority:10012")["services"]

        def dependencies(name):
            direct = set(services[name].get("depends_on", {}))
            return direct.union(*(dependencies(d) for d in direct))

        for name in ISSUERS:
            self.assertEqual("base-subscription" in dependencies(name), name != "base-audit", name)

    def test_isolated_services(self):
        config = subprocess.check_output([BASE / "isolated-config.sh"], input="server: {name: shared-task}\n", text=True)
        self.assertEqual(yaml.safe_load(config), {"server": {"name": "shared-task"}, "tenantValidity": {"disabled": True}})
        for path in (BASE.parents[2] / "docker/acceptance").rglob("*.sh"):
            self.assertNotRegex(path.read_text(), r"(?m)^tenantValidity:.*disabled", str(path))

    def test_generate_credentials(self):
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp) / "tenant-validity"
            cmd = [BASE / "tenant-validity/generate-keys.sh", target]
            subprocess.run(cmd, check=True)
            self.assertEqual(target.stat().st_mode & 0o777, 0o700)
            signer, verifier = target / "signer.pem", target / "verifier.pem"
            self.assertEqual(set(target.iterdir()), {signer, verifier})
            self.assertNotEqual(subprocess.run(cmd, capture_output=True).returncode, 0)
            self.assertTrue(signer.read_bytes().startswith(b"-----BEGIN PRIVATE KEY-----"))
            self.assertTrue(verifier.read_bytes().startswith(b"-----BEGIN PUBLIC KEY-----"))
            self.assertFalse(b"PRIVATE KEY" in verifier.read_bytes())
            public = subprocess.check_output(["openssl", "pkey", "-in", signer, "-pubout"])
            self.assertTrue(verifier.read_bytes().startswith(public))
            marker = b"-----BEGIN OIPIVOT TENANT SCOPE KEY-----\n"
            scope = verifier.read_bytes().split(marker)[1]
            self.assertTrue(signer.read_bytes().endswith(marker + scope))
            self.assertEqual(len(base64.b64decode(scope.splitlines()[0], validate=True)), 32)


if __name__ == "__main__":
    unittest.main()
