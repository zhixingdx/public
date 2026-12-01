"""解析当前 Compose 的真实卷名与挂载，启动和冷备份共用。"""
import base64
import json
import os
import re
import stat
from pathlib import Path
import subprocess
import tempfile

BASE = Path(__file__).resolve().parent


def layout(env_file=None, init_origin=False):
    env_file = env_file or (".env.local" if (BASE / ".env.local").is_file() else ".env.example")
    command = ["docker", "compose", "--env-file", env_file, "-f", "compose.yaml",
               "--profile", "extended", "config", "--no-env-resolution", "--format", "json"]
    config = json.loads(subprocess.check_output(command, cwd=BASE))
    if init_origin:
        port = next(p["published"] for p in config["services"]["web"]["ports"] if p["target"] == 443)
        os.environ.setdefault("PLATFORM_STORAGE_ORIGIN", f"https://localhost:{port}")
    mount = next(v for v in config["services"]["mysql"]["volumes"] if v["target"] == "/run/db-root")
    return (Path(mount["source"]).parent, config["name"],
            {k: v["name"] for k, v in config["volumes"].items()}, config["services"]["redis"]["image"])


def existing_volumes(volumes):
    names = subprocess.check_output(["docker", "volume", "ls", "--format", "{{.Name}}"], text=True).splitlines()
    return {k: v for k, v in volumes.items() if v in names}


def configure_login(path, template, phone):
    current = path.read_text()
    password_only = template.split("  third_oauth:", 1)[0]
    if phone and current == template:
        current = password_only.replace("adminPhone: ''", f"adminPhone: '{phone}'")
        path.write_text(current)
    # 旧版将自动生成的文件设为 0600。只修复这种文件，自定义 OAuth 配置沿用原权限。
    if stat.S_IMODE(path.stat().st_mode) == 0o600 and re.sub(
        r"adminPhone: '[0-9]{6,15}'", "adminPhone: ''", current, count=1
    ) == password_only:
        path.chmod(0o644)


# Static 将平台桶中的对象转存到 artifact-transfer/tenants/<租户>/...。
TRANSFER_PROCESSOR = {"code": "transfer", "version": "1.0.0", "title": "对象转存",
                      "category": "transfer", "implementation": "builtin/transfer-v1"}
REMOTE_TRANSFER_PROCESSOR = {**TRANSFER_PROCESSOR, "code": "remote_transfer", "title": "远程转存"}
STATIC_TRANSFER_POLICY = {"callerService": "base-static:platform-files", "allowedProfileCodes": ["platform-files"],
                          "allowedTargetPrefixes": ["artifact-transfer/tenants"], "allowedOperationCodes": ["remote_transfer"]}


def upgrade_artifact_seeds(path):
    # 仅升级旧版生成的两份默认清单，自定义 YAML、处理器和授权仍由部署者维护。
    content = path.read_text()
    if not content.lstrip().startswith("{"):
        return
    config = json.loads(content)
    extra = config.get("extra")
    if not isinstance(extra, dict):
        return
    previous = {"callerService": "base-static", "allowedProfileCodes": ["platform-files"],
                "allowedTargetPrefixes": ["tenants"], "allowedOperationCodes": ["transfer"]}
    if (extra.get("initProcessors") != {"data": [TRANSFER_PROCESSOR]} or
            extra.get("initCallerPolicies") != {"data": [previous]}):
        return
    extra["initProcessors"]["data"].append(REMOTE_TRANSFER_PROCESSOR)
    extra["initCallerPolicies"]["data"] = [STATIC_TRANSFER_POLICY]
    with tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False) as out:
        json.dump(config, out, ensure_ascii=False, indent=2)
    replacement = Path(out.name)
    replacement.chmod(stat.S_IMODE(path.stat().st_mode))
    replacement.replace(path)


CORE_SERVICES = ("audit", "safe", "user", "tenant", "iam")
EXTENDED_SERVICES = ("analysis", "crdt", "im", "notify", "ontology", "rag", "rtc", "stat", "subscription", "wechat", "workflow")


def check_material(root, has_volumes, extended_services=EXTENDED_SERVICES):
    # 已有卷可能只剩一部分。找不到原配置时须先恢复，避免给旧密文配上新密钥。
    groups = {
        ".": ["db-root", "init.sql", "staff-password", "iam/login.local.yaml",
              "ca/key", "ca/cert", "web-tls/key.pem", "web-tls/cert.pem",
              *(f"{name}-tls/{file}" for name in ("audit", "collector") for file in ("key.pem", "cert.pem", "ca.pem")),
              *(f"{name}/config.local.yaml" for name in CORE_SERVICES),
              *(f"{name}/fields.json" for name in ("iam", "user", "tenant")),
              "iam/password.pem", "user/password.pem"],
        "tenant-identity": ["db-root", "init.sql", "iam/config.local.yaml", "iam/fields.json", "iam/password.pem"],
        "management": ["hydra.env", "temporal.env", "storage.env", "credentials.json", "fields.json",
                       "artifact.yaml", "static.yaml", "setup.sql"],
        "dataset": ["config.local.yaml", "setup.sql"],
    }
    for name in extended_services:
        files = ["config.yaml"]
        if name != "crdt":
            files.append("setup.sql")
        if name == "wechat":
            files.append("fields.json")
        groups[f"extended/{name}"] = files
    invalid = []
    for group, files in groups.items():
        folder = root / group
        if not has_volumes and not folder.exists():
            continue
        for name in files:
            path = folder / name
            try:
                if not path.is_file() or path.stat().st_size == 0:
                    raise ValueError()
                if path.name == "fields.json":
                    keys = json.loads(path.read_text())
                    if keys["active"] not in keys["encryption"]:
                        raise ValueError()
                    for value in [*keys["encryption"].values(), keys["index"]]:
                        if len(base64.b64decode(value, validate=True)) != 32:
                            raise ValueError()
                if (path.suffix == ".yaml" and path.name != "login.local.yaml"
                        and group != "extended/crdt" and path.read_text().lstrip().startswith("{")):
                    config = json.loads(path.read_text())
                    if not config["data"]["secret"] or not config["data"]["database"]["source"]:
                        raise ValueError()
                if path.name == "credentials.json":
                    keys = json.loads(path.read_text())
                    if not (keys["accessKeyID"] and keys["secretAccessKey"]):
                        raise ValueError()
                if path.suffix == ".env":
                    required = {"storage.env": ["MINIO_ROOT_USER", "MINIO_ROOT_PASSWORD"],
                                "temporal.env": ["MYSQL_PWD"], "hydra.env": ["DSN", "SECRETS_SYSTEM"]}
                    entries = dict(line.split("=", 1) for line in path.read_text().splitlines() if "=" in line)
                    if any(not entries.get(k, "").strip() for k in required[path.name]):
                        raise ValueError()
            except (ValueError, KeyError, TypeError, AttributeError, OSError):
                invalid.append(str(path.relative_to(root)))
    if invalid:
        raise SystemExit(f"本地凭据不完整（{root}）。请从同一次备份恢复配置与数据卷，再启动。缺失或无效文件：" +
                         "、".join(invalid))
