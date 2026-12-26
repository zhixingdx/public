"""首次建立本地部署材料，重跑保留原密钥。"""
import base64
import fcntl
import json
import os
import re
from pathlib import Path
from workflow_tls import (prepare_eval_tls, prepare_model_tls, prepare_knowledge_tls, prepare_project_ai_tls, prepare_workflow_tls,
                          prepare_trade_tls, prepare_return_tls, prepare_catalog_clients, prepare_checkout_tls, prepare_stock_server_tls,
                          prepare_fulfillment_tls, prepare_subscription_tls, prepare_invoice_server, prepare_finance_client)
import secrets
import shutil
import subprocess
import tempfile
import sys

from state import (local_watch_policy, CORE_SERVICES, EXTENDED_SERVICES, PROJECT_EXTENDED_SERVICES, REDIS_OVERRIDE_EXTENDED_SERVICES,
                   REMOTE_TRANSFER_PROCESSOR, STATIC_TRANSFER_POLICY, TRANSFER_PROCESSOR, VIDEO_PROCESSOR,
                   DEVICE_VIDEO_POLICY, check_material, create_field_keys, FIELD_KEY_SERVICES,
                   configure_login, existing_volumes, layout, prepare_audit_events, strip_legacy_project,
                   read_local_config, replace_config, upgrade_artifact_seeds, upgrade_local_service_config)

here = Path(__file__).resolve().parent
# 业务 IAM 的官方单位与平台审计租户分别初始化。
BUSINESS_OFFICIAL_TENANT_ID = "10000"

PROJECT_DEPENDENCIES = {
    "shared-task": "shared-task:10107", "base-im": "base-im:10018",
    "shared-comment": "shared-comment:10112", "base-static": "base-static:10004",
    "shared-ai": "shared-ai:15105", "shared-approval": "shared-approval:10106",
}


def configure_project_ai(name, config):
    # 每个容器只挂载自己的一张双用途叶证书和公开信任根。
    leaf = {"certFile": "/project-ai-tls/cert.pem", "keyFile": "/project-ai-tls/key.pem"}
    server_tls = {**leaf, "clientCAFile": "/project-ai-tls/ca.pem"}
    client_tls = {**leaf, "caFile": "/project-ai-tls/ca.pem"}
    extra = config["extra"]
    services = config.setdefault("services", {})
    if name == "shared-project":
        config.setdefault("server", {}).setdefault("grpc", {}).setdefault("mtls", server_tls)
        extra.setdefault("aiTLS", {**client_tls, "serverName": "shared-ai"})
        if services.get("shared-ai") == "shared-ai:10105":
            services["shared-ai"] = PROJECT_DEPENDENCIES["shared-ai"]
    else:
        services.setdefault("shared-project", "shared-project:10115")
        extra.setdefault("projectServer", {"addr": "0.0.0.0:15105", "mtls": server_tls})
        extra.setdefault("projectTLS", {**client_tls, "serverName": "shared-project"})
        extra.setdefault("runFieldKeyFile", "/run/secrets/ai-run-fields.json")
        callers = extra.get("boundCallers", ["shared-studio", "shared-operations"])
        extra["boundCallers"] = [caller for caller in callers if caller != "shared-project"]


def write(path, content, mode=0o444):
    path.write_text(content)
    path.chmod(mode)


def b64(value):
    return base64.b64encode(value).decode()


def run(*args):
    subprocess.run(args, check=True, stdout=subprocess.DEVNULL)


def prepare(root, image):
    web = root / "web-tls"
    web.mkdir()
    run("mkcert", "-cert-file", web / "cert.pem", "-key-file", web / "key.pem",
        "localhost", "127.0.0.1", os.getenv("PLATFORM_HOST", "platform.local.huashicloud.com"))

    shutil.copyfile(Path(subprocess.check_output(["mkcert", "-CAROOT"], text=True).strip()) / "rootCA.pem", web / "rootCA.pem")

    ca = root / "ca"
    ca.mkdir()
    run("openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256",
        "-nodes", "-days", "825", "-subj", "/CN=OIPivot Local Audit", "-keyout", ca / "key", "-out", ca / "cert")
    for name, usage in [("audit", "clientAuth"), ("collector", "serverAuth")]:
        tls = root / (name + "-tls")
        tls.mkdir()
        run("openssl", "req", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256",
            "-nodes", "-subj", "/CN=" + name, "-keyout", tls / "key.pem", "-out", ca / "req")
        (ca / "ext").write_text(f"subjectAltName=DNS:{name}\nextendedKeyUsage={usage}\n")
        run("openssl", "x509", "-req", "-in", ca / "req", "-CA", ca / "cert", "-CAkey", ca / "key",
            "-CAcreateserial", "-days", "825", "-extfile", ca / "ext", "-out", tls / "cert.pem")
        shutil.copyfile(ca / "cert", tls / "ca.pem")
        tls.chmod(0o755)
        for path in tls.iterdir():
            path.chmod(0o444)
    prepare_audit_events(root, image)
    sql = []
    write(root / "db-root", secrets.token_hex(24))
    for service in CORE_SERVICES:
        folder = root / service
        folder.mkdir()
        password = secrets.token_hex(24)
        sql.extend([f"CREATE DATABASE {service};", f"CREATE USER '{service}'@'%' IDENTIFIED BY '{password}';",
                    f"GRANT ALL ON {service}.* TO '{service}'@'%';", f"USE {service};"])
        extra = {"project": "oipivot-local", "auditProducer": {"unscopedTenant": "1000"}}
        if service == "tenant":
            extra["initRealms"] = {"data": [{"name": "default", "payload": {"title": "OIPivot", "webProfile": {
                "kind": "realm-web-profile", "version": 1, "brand": {}, "theme": {}, "assetManifest": [], "documentMeta": {},
                "homepage": {"kind": "yimoka.designable.runtime-document", "version": 1,
                             "metadata": {"scenarioId": "website"}, "schema": {"type": "object", "properties": {}}},
            }}}]}
        if service == "iam":
            extra.update(allow_password_login=True, staff_token_strong=True, disable_join_openings=True)
        if service == "audit":
            extra = {"producer": {"project": "oipivot-local"}, "audit": {
                "defaultDestination": "local", "destinations": {"local": {
                    "endpoint": "collector:4317", "serverName": "collector", "timeoutSeconds": 5,
                    "caFile": "/tls/ca.pem", "certFile": "/tls/cert.pem", "keyFile": "/tls/key.pem"}}}}
        config = {"extra": extra, "data": {"noCreateSchema": False, "secret": secrets.token_hex(16),
                  "database": {"driver": "mysql", "source": f"{service}:{password}@tcp(mysql:3306)/{service}?parseTime=true"},
                  "cache": {"prefix": f"base-{service}:", "expiration": 600}}}
        write(folder / "config.local.yaml", json.dumps(config, ensure_ascii=False, indent=2))
        if service in ("iam", "tenant", "user"):
            keys = {"active": "v1", "encryption": {"v1": b64(secrets.token_bytes(32))}, "index": b64(secrets.token_bytes(32))}
            write(folder / "fields.json", json.dumps(keys))
        if service in ("iam", "user"):
            run("openssl", "genpkey", "-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256", "-out", folder / "password.pem")
            (folder / "password.pem").chmod(0o444)
    write(root / "init.sql", "\n".join(sql) + "\n")
    password = secrets.token_urlsafe(24)
    write(root / "staff-password", password, 0o600)
    write(root / "iam/login.local.yaml", login_template(password), 0o644)


def login_template(password):
    template = (here / "login.example.yaml").read_text()
    return template.replace("adminPhone: ''", "adminPhone: ''\n      adminPassword: " + json.dumps(password), 1)


def prepare_tenant_identity(root):
    """独立初始化普通 IAM 的员工目录和凭据密钥。"""
    write(root / "db-root", secrets.token_hex(24))
    sql = []
    name = "iam"
    folder = root / name
    folder.mkdir()
    password = secrets.token_hex(24)
    sql.extend([f"CREATE DATABASE {name};", f"CREATE USER '{name}'@'%' IDENTIFIED BY '{password}';",
                f"GRANT ALL ON {name}.* TO '{name}'@'%';", f"USE {name};"])
    config = {
        "extra": {"project": "oipivot-local", "auditProducer": {"unscopedTenant": "1000"}},
        "data": {"noCreateSchema": False, "secret": secrets.token_hex(16),
                 "database": {"driver": "mysql", "source": f"{name}:{password}@tcp(identity-mysql:3306)/{name}?parseTime=true"},
                 "redis": {"isSingle": True, "addr": "identity-redis:6379"},
                 "cache": {"prefix": f"tenant-{name}:", "expiration": 600}},
    }
    config["manageAuth"] = {"type": "iam", "addr": "platform-base-iam:10006", "tenantID": "1000"}
    config["extra"].update(allow_password_login=True, staff_token_strong=True)
    keys = {"active": "v1", "encryption": {"v1": b64(secrets.token_bytes(32))}, "index": b64(secrets.token_bytes(32))}
    write(folder / "fields.json", json.dumps(keys))
    run("openssl", "genpkey", "-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256", "-out", folder / "password.pem")
    (folder / "password.pem").chmod(0o444)
    write(folder / "config.local.yaml", json.dumps(config, indent=2))
    write(root / "init.sql", "\n".join(sql) + "\n")


def configure_official_tenant(root, phone=""):
    """为新旧工作台的业务 IAM 补齐官方单位。口令独立，重启不覆盖部署者的种子。"""
    path = root / "tenant-identity/iam/config.local.yaml"
    content = path.read_text()
    if not content.lstrip().startswith("{"):
        return  # 自定义 YAML 由部署者维护。
    config = json.loads(content)
    extra = config["extra"]
    seeds = extra.setdefault("initTenants", {"data": []})
    if not isinstance(seeds, dict) or set(seeds) != {"data"}:
        return
    for item in seeds["data"]:
        if str(item.get("id")) == BUSINESS_OFFICIAL_TENANT_ID:
            if item.get("kind") != "official" or item.get("realm", "default") != "default":
                raise SystemExit(f"业务 IAM 租户 {BUSINESS_OFFICIAL_TENANT_ID} 已配置为其他类型或渠道，无法初始化官方单位。")
            return
    if not phone:
        login = (root / "iam/login.local.yaml").read_text()
        match = re.search(r"""(?m)^\s*adminPhone:\s*['"]?([0-9]{6,15})['"]?\s*$""", login)
        if not match:
            return  # 等待首次配置管理员手机号。
        phone = match[1]
    if not re.fullmatch(r"[0-9]{6,15}", phone):
        raise SystemExit("OIPIVOT_OFFICIAL_ADMIN_PHONE 需填写 6 至 15 位数字。")
    seeds["data"].append({
        "id": BUSINESS_OFFICIAL_TENANT_ID, "name": "官方单位", "realm": "default", "kind": "official",
        "timezone": "Asia/Shanghai", "adminPhone": phone, "adminPassword": secrets.token_urlsafe(24),
        "tenantModules": ["admin"], "staffRoles": ["admin"],
    })
    with tempfile.TemporaryDirectory(dir=path.parent) as staging:
        tmp = Path(staging) / path.name
        write(tmp, json.dumps(config, ensure_ascii=False, indent=2), path.stat().st_mode & 0o777)
        tmp.replace(path)


def prepare_management(root):
    """扩展现有本机项目时只补齐这些服务的独立库和密钥。"""
    passwords = {name: secrets.token_hex(24) for name in ("artifact", "static", "hydra", "temporal")}
    sql = []
    for name, user in (("artifact", "artifact"), ("static", "static"), ("hydra", "hydra"),
                       ("temporal", "temporal"), ("temporal_visibility", "temporal")):
        sql.extend([f"CREATE DATABASE IF NOT EXISTS {name};",
                    f"CREATE USER IF NOT EXISTS '{user}'@'%' IDENTIFIED BY '{passwords[user]}';",
                    f"GRANT ALL ON {name}.* TO '{user}'@'%';"])
    write(root / "setup.sql", "\n".join(sql) + "\n", 0o600)
    key, secret = "platform-files", secrets.token_hex(32)
    write(root / "storage.env", f"MINIO_ROOT_USER={key}\nMINIO_ROOT_PASSWORD={secret}\n", 0o600)
    write(root / "credentials.json", json.dumps({"accessKeyID": key, "secretAccessKey": secret}))
    write(root / "hydra.env", f"DSN=mysql://hydra:{passwords['hydra']}@tcp(mysql:3306)/hydra?parseTime=true\nSECRETS_SYSTEM={secrets.token_hex(32)}\n", 0o600)
    write(root / "temporal.env", f"MYSQL_PWD={passwords['temporal']}\n", 0o600)
    write(root / "fields.json", json.dumps({"active": "v1", "encryption": {"v1": b64(secrets.token_bytes(32))}, "index": b64(secrets.token_bytes(32))}))
    for name in ("static", "artifact"):
        extra = {"auditProducer": {"unscopedTenant": "1000"}}
        if name == "static":
            # 浏览器 PUT 和 GET 都通过本机同源网关，内网任务单独使用对象存储地址。
            extra["storage"] = {"use_platform": True, "platform": {
                "provider": "custom", "secret_id": key, "secret_key": secret, "artifact_profile_code": "platform-files",
                "bucket": {"bucket": "platform-files", "region": "us-east-1", "dir": "tenants",
                           "endpoint": os.getenv("PLATFORM_STORAGE_ORIGIN", "https://localhost:8002"),
                           "internalEndpoint": "http://object-store:9000", "internalEndpointPathStyle": True}}}
        else:
            extra["initStorageProfiles"] = {"data": [{"code": "platform-files", "name": "本地文件",
                "region": "us-east-1", "bucket": "platform-files", "endpoint": "http://object-store:9000",
                "usePathStyle": True, "credentialRef": "file:///run/platform-storage.json", "switch": True}]}
            extra["initProcessors"] = {"data": [TRANSFER_PROCESSOR, REMOTE_TRANSFER_PROCESSOR, VIDEO_PROCESSOR]}
            extra["initCallerPolicies"] = {"data": [STATIC_TRANSFER_POLICY, DEVICE_VIDEO_POLICY]}
        config = {"extra": extra, "workflow": {"hostPort": "temporal:7233", "namespace": "default"},
                  "services": {"base-artifact": "base-artifact:10014", "base-audit": "base-audit:10012"},
                  "data": {"noCreateSchema": False, "secret": secrets.token_hex(16), "database": {
                      "driver": "mysql", "source": f"{name}:{passwords[name]}@tcp(mysql:3306)/{name}?parseTime=true"}}}
        write(root / (name + ".yaml"), json.dumps(config, ensure_ascii=False, indent=2))


def prepare_dataset(root):
    """为本机 Dataset 初始化独立库，保留已有工作台配置。"""
    password = secrets.token_hex(24)
    sql = [
        "CREATE DATABASE IF NOT EXISTS dataset;",
        f"CREATE USER IF NOT EXISTS 'dataset'@'%' IDENTIFIED BY '{password}';",
        "GRANT ALL ON dataset.* TO 'dataset'@'%';",
        "USE dataset;",
    ]
    config = {
        "extra": {"auditProducer": {"unscopedTenant": "1000"}},
        "data": {"noCreateSchema": False, "secret": secrets.token_hex(16), "database": {
            "driver": "mysql", "source": f"dataset:{password}@tcp(mysql:3306)/dataset?parseTime=true"}},
    }
    write(root / "setup.sql", "\n".join(sql), 0o600)
    write(root / "config.local.yaml", json.dumps(config, indent=2))


def tenant_web_origin():
    return os.getenv("TENANT_WEB_ORIGIN", f"https://localhost:{os.getenv('TENANT_WEB_PORT', '8011')}")


def prepare_extended(folder, name):
    """单独分配账号和加密材料，已有配置由本机维护。"""
    if name == "crdt":
        origins = [os.getenv("PLATFORM_STORAGE_ORIGIN", "https://localhost:8002")]
        tenant_origin = tenant_web_origin()
        if tenant_origin not in origins:
            origins.append(tenant_origin)
        config = {
            "services": {"shared-resource": "shared-resource:10108"},
            "extra": {"crdt": {"owners": ["shared-resource"], "allowedOrigins": origins}},
            "data": {"redis": {"isSingle": True, "addr": "redis:6379"}},
        }
    else:
        password = secrets.token_hex(24)
        db_name = name.replace("-", "_")
        commerce = name in ("shared-finance", "shared-aftersale", "shared-invoice", "shared-cart", "shared-promotion", "shared-catalog", "shared-fulfillment", "shared-inventory", "shared-payment", "shared-trade")
        dsn_params = "parseTime=true&loc=UTC" if commerce or name == "shared-calendar" else "parseTime=true"
        extra = {"auditProducer": {"unscopedTenant": "1000"}}
        if name in PROJECT_EXTENDED_SERVICES:
            extra["project"] = "oipivot-local"
        if name == "im":
            extra["notifyCallers"] = ["shared-approval", "shared-task", "shared-project"]
        # 官方模板由审批服务管理。来源按当前租户解析已发布绑定。
        if name == "shared-approval":
            extra["officialTenantID"] = os.getenv("APPROVAL_PROCESS_OWNER") or BUSINESS_OFFICIAL_TENANT_ID
            extra["initProcesses"] = {"file": "/usr/share/oipivot/approval/processes.json"}
        if name == "shared-project":
            extra["filePublicOrigin"] = os.getenv("PLATFORM_STORAGE_ORIGIN", "https://localhost:8002").rstrip("/")
            extra["fileInternalOrigin"] = "http://object-store:9000"
        if name == "shared-assessment":
            keys = ["subject", "competency"]
            tenant = os.getenv("ASSESSMENT_METADATA_TENANT", "10000")
            extra["metadata"] = {tenant: {"edu.assessment": {"read": keys, "write": keys, "filter": keys}}}
        if name == "shared-elearning":
            extra["ownerService"] = os.getenv("ELEARNING_OWNER_SERVICE", "edu-bff")
            extra["ticketKey"] = secrets.token_hex(32)
            extra["metadataSpace"] = os.getenv("ELEARNING_METADATA_SPACE", "edu.elearning")
            extra["mediaEndpoint"] = os.getenv("ELEARNING_MEDIA_ENDPOINT", "edu-bff:10309")
        if name == "analysis":
            extra["artifact"] = {"targetProfileCode": "platform-files", "targetKeyPrefix": "base-analysis"}
        if name == "device":
            extra["callers"] = ["shared-facility"]
        if name == "rtc":
            extra["callers"] = {
                "shared-facility": {"shared-facility": ["terminal.endpoint", "terminal.whiteboard"]},
            }
            extra["capabilities"] = {
                "shared-facility": {
                    "shared-facility": {
                        "terminal.endpoint": ["endpoint"],
                        "terminal.whiteboard": ["collaboration", "capacity.exempt"],
                    }
                },
            }
        if name == "shared-studio":
            extra["metadataSpace"] = os.getenv("STUDIO_METADATA_SPACE", "")
        if name == "knowledge":
            extra["runtimeCallers"] = ["shared-ai", "shared-studio"]
            extra["officialTenantID"] = "1000"
            extra["runtimeTLS"] = {"certFile": "/knowledge-tls/cert.pem", "keyFile": "/knowledge-tls/key.pem", "caFile": "/knowledge-tls/ca.pem"}
        if name == "shared-member":
            extra["allowedMemberIDCallers"] = ["shared-operations"]
            extra["allowedMemberValidationCallers"] = ["shared-task", "shared-operations", "shared-project", "shared-calendar"]
        if name == "shared-task":
            # 仅为仓库自带的两个演示租户开放成员办理，生产环境需显式授权。
            extra["memberTenants"] = ["tw-local-east", "tw-local-west"]
            extra["memberDispatchTenants"] = ["tw-local-east", "tw-local-west"]
        if name == "shared-ai":
            extra["tokenIssuers"] = ["shared-facility"]
            storage_origin = os.getenv("PLATFORM_STORAGE_ORIGIN", "https://localhost:8002").rstrip("/")
            extra["publicBaseURL"] = tenant_web_origin()
            extra["officialTenantID"] = "1000"
            extra["baseStaticAddr"] = "base-static:10004"
            extra["trustedAttachmentURLPrefixes"] = [
                storage_origin + "/platform-files",
                "http://object-store:9000/platform-files",
            ]
        if name == "shared-facility":
            extra["sharedAIAddr"] = "shared-ai:10105"
            extra["baseStaticAddr"] = "base-static:10004"
            extra["baseRtcAddr"] = "base-rtc:10008"
        if name == "shared-resource":
            extra["trustedStorageHosts"] = ["object-store", "localhost", "127.0.0.1"]
            extra["noteWebSocketURL"] = tenant_web_origin().replace("https://", "wss://", 1).replace("http://", "ws://", 1) + "/api/base/crdt/portal/ws"
        data = {
            "noCreateSchema": False,
            "secret": secrets.token_hex(16),
            "database": {"driver": "mysql", "source": f"{db_name}:{password}@tcp(mysql:3306)/{db_name}?{dsn_params}"},
        }
        if name in REDIS_OVERRIDE_EXTENDED_SERVICES:
            data["redis"] = {"isSingle": True, "addr": "redis:6379"}
        config = {"extra": extra, "data": data}
        if name == "knowledge":
            config["server"] = {"grpc": {"mtls": {"certFile": "/knowledge-tls/cert.pem", "keyFile": "/knowledge-tls/key.pem",
                                                 "clientCAFile": "/knowledge-tls/ca.pem"}}}
        if name in ("eval", "shared-finance", "shared-aftersale", "shared-invoice", "shared-cart", "shared-promotion", "shared-payment", "shared-trade"):
            config["workflow"] = {"hostPort": "temporal:7233", "namespace": "default"}
        if name == "shared-trade":
            extra["commerceTLS"] = {"certFile": "/trade/cert.pem", "keyFile": "/trade/key.pem",
                                    "caFile": "/trade/ca.pem",
                                    "serverNames": {"shared-payment": "shared-payment", "shared-catalog": "shared-catalog"}}
        if name == "shared-project":
            config["services"] = PROJECT_DEPENDENCIES.copy()
        if name in ("shared-project", "shared-ai"):
            configure_project_ai(name, config)
        if name == "shared-task":
            config["services"] = {"base-im": "base-im:10018"}
        if name == "shared-operations":
            config["services"] = {"shared-task": "shared-task:10107"}
        if name == "stat":
            # 只适用于本机测试库，禁止将测试拓扑声明注入部署环境。
            config["server"] = {"env": "test"}
            data["database"].update(maxOpenConns=20, maxIdleConns=5)
            extra["engagement"] = local_watch_policy()
        collation = " CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin" if commerce else ""
        sql = [f"CREATE DATABASE IF NOT EXISTS `{db_name}`{collation};",
               f"CREATE USER IF NOT EXISTS '{db_name}'@'%' IDENTIFIED BY '{password}';",
               f"GRANT ALL ON `{db_name}`.* TO '{db_name}'@'%';"]
        write(folder / "setup.sql", "\n".join(sql) + "\n", 0o600)
        if name in FIELD_KEY_SERVICES:
            create_field_keys(folder / "fields.json")
        if name == "shared-member":
            run("openssl", "genpkey", "-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256",
                "-out", folder / "password.pem")
            (folder / "password.pem").chmod(0o444)
    write(folder / "config.yaml", json.dumps(config, ensure_ascii=False, indent=2), 0o644)


def selected_extensions(target):
    """购物车和营销各用本服务的账号核验证书，独立启用。"""
    enabled = list(EXTENDED_SERVICES)
    for service in ("cart", "promotion"):
        if os.getenv(f"OIPIVOT_{service.upper()}_PROFILE") != "extended":
            enabled.remove(f"shared-{service}")
            continue
        for name in ("cert.pem", "key.pem", "ca.pem"):
            path = target / f"{service}-account-tls" / name
            if not path.is_file() or not path.stat().st_size:
                raise SystemExit(f"缺少 shared-{service} 账号归档专用凭据 {path}，请向本项目部署方取得材料。")
    return tuple(enabled)


def initialize_extended(target, extended_services=EXTENDED_SERVICES):
    extended = target / "extended"
    if "eval" in extended_services or "shared-ai" in extended_services:
        prepare_eval_tls(target)
    if {"shared-project", "shared-ai"}.intersection(extended_services):
        prepare_project_ai_tls(target)
    finance = "shared-finance" in extended_services
    if finance or {"shared-invoice", "shared-cart", "shared-promotion", "shared-trade", "shared-catalog", "shared-inventory", "shared-payment", "shared-fulfillment"}.intersection(extended_services):
        prepare_trade_tls(target)
        if finance:
            prepare_finance_client(target / "commerce-tls", "payment", True)
        prepare_catalog_clients(target, fulfillment=bool({"shared-fulfillment", "shared-trade"}.intersection(extended_services)),
                                cart="shared-cart" in extended_services, promotion="shared-promotion" in extended_services, invoice="shared-invoice" in extended_services, finance=True if finance else None)
        prepare_subscription_tls(target)
    for service in ("cart", "promotion"):
        if f"shared-{service}" in extended_services:
            prepare_checkout_tls(target, service)
    if finance or {"shared-trade", "shared-aftersale", "shared-invoice"}.intersection(extended_services):
        prepare_return_tls(target, finance=finance)
    if finance or "shared-invoice" in extended_services:
        prepare_invoice_server(target, finance=finance)
    if "shared-inventory" in extended_services:
        prepare_stock_server_tls(target)
    if finance or "shared-fulfillment" in extended_services or "shared-trade" in extended_services:
        prepare_fulfillment_tls(target, finance=finance)
    if extended.exists():
        for name in extended_services:
            if name not in PROJECT_EXTENDED_SERVICES and name != "crdt":
                strip_legacy_project(extended / name / "config.yaml")
    missing = [name for name in extended_services if not (extended / name).exists()]
    if not missing:
        return
    with tempfile.TemporaryDirectory(dir=target) as staging:
        root = Path(staging) / "extended"
        root.mkdir(mode=0o700)
        for name in missing:
            folder = root / name
            folder.mkdir(mode=0o700)
            prepare_extended(folder, name)
        if extended.exists():
            for name in missing:
                (root / name).rename(extended / name)
        else:
            # 旧工作台升级途中中断时，整组新材料可安全重试。
            root.rename(extended)


def enable_project_dependencies(target):
    """显式升级旧版脚本生成的本地配置，保留已有地址、密钥和调用方。"""
    extended = target / "extended"
    configs = {}
    for service in ("shared-approval", "shared-member", "shared-ai", "im", "shared-task", "shared-project"):
        path = extended / service / "config.yaml"
        if path.is_symlink() or not path.is_file() or not path.read_text().lstrip().startswith("{"):
            raise SystemExit(f"请为自定义配置 {path} 手工核对项目接入项。")
        configs[service] = json.loads(path.read_text())
    approval = configs["shared-approval"]["extra"]
    approval.setdefault("officialTenantID", os.getenv("APPROVAL_PROCESS_OWNER") or BUSINESS_OFFICIAL_TENANT_ID)
    approval.setdefault("initProcesses", {"file": "/usr/share/oipivot/approval/processes.json"})
    project = configs["shared-project"]
    # 新版审批读取办理租户自己的发布绑定，旧模板归属字段不再被项目服务接受。
    project["extra"].pop("processOwner", None)
    if not any(k in project["extra"] for k in ("filePublicOrigin", "fileInternalOrigin")):
        project["extra"].update(filePublicOrigin=os.getenv("PLATFORM_STORAGE_ORIGIN", "https://localhost:8002").rstrip("/"),
                                fileInternalOrigin="http://object-store:9000")
    for name, addr in PROJECT_DEPENDENCIES.items():
        project.setdefault("services", {}).setdefault(name, addr)
    for service in ("shared-project", "shared-ai"):
        configure_project_ai(service, configs[service])
    for service, key, initial in (
        ("im", "notifyCallers", ["shared-approval", "shared-task"]),
        ("shared-member", "allowedMemberValidationCallers", ["shared-task", "shared-operations"]),
    ):
        allowed = configs[service]["extra"].setdefault(key, initial)
        if "shared-project" not in allowed:
            allowed.append("shared-project")
    configs["shared-task"]["extra"].setdefault("memberTenants", ["tw-local-east", "tw-local-west"])
    for service, config in configs.items():
        path = extended / service / "config.yaml"
        if json.loads(path.read_text()) != config:
            replace_config(path, config)


STORAGE_CLIENTS = (
    "base-iam", "base-tenant", "base-user", "base-dataset", "base-static", "base-device",
    "base-analysis", "shared-member", "shared-content", "shared-catalog", "shared-operations",
    "shared-ai", "shared-studio", "shared-assessment",
)


def prepare_storage_clients(root):
    """各服务仅接收自己的 Static 调用身份和匹配前缀。桶凭据留在存储服务。"""
    origin = os.getenv("PLATFORM_STORAGE_ORIGIN", "https://localhost:8002").rstrip("/")
    host = origin + "/platform-files"
    for name in STORAGE_CLIENTS:
        path = root / (name + ".storage.yaml")
        config = {"services": {"base-static": "base-static:10004"}, "data": {"objectStore": {
            "mode": "static", "service": name, "host": host, "s3Presign": {
                "confirmTemporary": True, "matchPrefixes": [f"static://managed/{name}", host + "/", "http://object-store:9000/platform-files/"]},
        }}}
        existing = path.exists() or path.is_symlink()
        if existing and (name != "base-device" or read_local_config(path) != config):
            continue
        if name == "base-device":
            config["extra"] = {"artifactOrigin": "http://object-store:9000"}
        if name == "base-static":
            config["extra"] = {"storage": {"platform": {"bucket": {"publicDir": "public"}}}}
        if existing:
            replace_config(path, config)
        else:
            write(path, json.dumps(config, indent=2))


def main():
    # 串行化同一部署目录的首次初始化，临时文件与最终文件位于同一文件系统。
    lock = os.open(here, os.O_RDONLY)
    fcntl.flock(lock, fcntl.LOCK_EX)
    target, _, volumes, image = layout(init_origin=True)
    has_volumes = bool(existing_volumes(volumes))
    if target.is_dir() and not any(target.iterdir()) and not has_volumes:
        target.rmdir()
    check_material(target, has_volumes)
    phone = os.getenv("OIPIVOT_ADMIN_PHONE", "")
    if phone and not re.fullmatch(r"[0-9]{6,15}", phone):
        raise SystemExit("OIPIVOT_ADMIN_PHONE 需填写 6 至 15 位数字。")
    if not target.exists():
        os.umask(0o077)
        target.parent.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=target.parent) as staging:
            root = Path(staging) / ".local"
            root.mkdir()
            prepare(root, image)
            root.rename(target)
    elif not (target / "audit-events").exists() or (target / "audit-events").stat().st_mode & 0o002:
        prepare_audit_events(target, image)
    configure_login(target / "iam/login.local.yaml", login_template((target / "staff-password").read_text()), phone)
    tenant_identity = target / "tenant-identity"
    if not tenant_identity.exists():
        os.umask(0o077)
        with tempfile.TemporaryDirectory(dir=target) as staging:
            root = Path(staging) / "tenant-identity"
            root.mkdir()
            prepare_tenant_identity(root)
            root.rename(tenant_identity)
    configure_official_tenant(target, os.getenv("OIPIVOT_OFFICIAL_ADMIN_PHONE", ""))
    if not (target / "management").exists():
        os.umask(0o077)
        with tempfile.TemporaryDirectory(dir=target) as staging:
            root = Path(staging) / "management"
            root.mkdir()
            prepare_management(root)
            root.rename(target / "management")
    else:
        upgrade_artifact_seeds(target / "management/artifact.yaml")
        upgrade_local_service_config(target / "management/artifact.yaml")
        upgrade_local_service_config(target / "management/static.yaml")
    if not (target / "dataset").exists():
        os.umask(0o077)
        with tempfile.TemporaryDirectory(dir=target) as staging:
            root = Path(staging) / "dataset"
            root.mkdir()
            prepare_dataset(root)
            root.rename(target / "dataset")
    else:
        upgrade_local_service_config(target / "dataset/config.local.yaml")
    prepare_storage_clients(target / "management")
    # 只把各宿主自己的公开配置目录挂入 Nginx。本机密钥保存在上级私有目录。
    for site in ("platform-web", "tenant-web"):
        folder = target / site
        if not folder.exists():
            folder.mkdir()
            folder.chmod(0o755)
    initialize_extended(target, selected_extensions(target))
    if os.getenv("OIPIVOT_ENABLE_PROJECT") == "1":
        enable_project_dependencies(target)
    prepare_workflow_tls(target)
    prepare_knowledge_tls(target)
    prepare_model_tls(target)
    if domain := os.getenv("OIPIVOT_LOCAL_DOMAIN"):
        from domain import configure
        configure(target, domain)
    check_material(target, True)
    print(target if sys.argv[1:] == ["--print-dir"] else f"本地配置位于 {target}。")


if __name__ == "__main__":
    main()
