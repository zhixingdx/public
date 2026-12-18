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


def prepare_audit_events(root, image):
    events = root / "audit-events"
    if events.is_symlink():
        raise SystemExit("审计目录不能是符号链接。")
    # 从 Docker 的 UID 映射设置权限；目录保留部署者的组，便于宿主冷备份。
    # 仅挂载日志目录。采集器以 UID 10001 轮换文件，新日志继承目录所属组。
    script = """
        cd /events
        group=$(stat -c %g .)
        [ ! -L audit.jsonl ]
        if [ ! -e audit.jsonl ]; then (umask 077; set -C; : > audit.jsonl); fi
        for log in audit.jsonl audit-*.jsonl audit-*.jsonl.gz; do
            [ ! -L "$log" ]
            [ -e "$log" ] || continue
            [ -f "$log" ] && [ "$(stat -c %h "$log")" = 1 ] || exit 1
            chown "10001:$group" "$log"
            chmod 0640 "$log"
        done
        chown "10001:$group" .
        chmod 2770 .
    """
    # 缺失目录只在初始化成功后出现，拉取镜像失败时可直接重试。
    with tempfile.TemporaryDirectory(dir=root) as staging:
        mount = events if events.exists() else Path(staging) / events.name
        mount.mkdir(mode=0o700, exist_ok=True)
        subprocess.run(["docker", "run", "--rm", "--network", "none", "--read-only",
                        "--platform", "linux/amd64", "--user", "0:0", "--entrypoint", "sh",
                        "-v", f"{mount}:/events", image, "-ec", script], check=True)
        if mount != events:
            mount.rename(events)


def configure_login(path, template, phone):
    current = path.read_text()
    password_only = template.split("  third_oauth:", 1)[0]
    # 兼容尚未填写手机号的旧模板，以及旧版生成的 0600 口令登录文件。
    timezone_line = "      timezone: Asia/Shanghai\n"
    if phone and current in (template, template.replace(timezone_line, "", 1)):
        current = password_only.replace("adminPhone: ''", f"adminPhone: '{phone}'")
        path.write_text(current)
    # 旧版将自动生成的文件设为 0600。只修复这种文件，自定义 OAuth 配置沿用原权限。
    if stat.S_IMODE(path.stat().st_mode) == 0o600 and re.sub(
        r"adminPhone: '[0-9]{6,15}'", "adminPhone: ''", current, count=1
    ) in (password_only, password_only.replace(timezone_line, "", 1)):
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
    replace_config(path, config)


def upgrade_local_service_config(path):
    # 初始化文件为 JSON。用户自行维护的 YAML 或符号链接由部署者管理。
    if path.is_symlink() or not path.is_file():
        return
    try:
        config = json.loads(path.read_text())
    except json.JSONDecodeError:
        return
    extra = config.get("extra") if isinstance(config, dict) else None
    if not isinstance(extra, dict):
        return
    changed = extra.get("project") == "oipivot-local"
    if changed:
        del extra["project"]
    if path.name == "static.yaml":
        bucket = extra
        for key in ("storage", "platform", "bucket"):
            bucket = bucket.get(key) if isinstance(bucket, dict) else None
        if (isinstance(bucket, dict) and bucket.get("internal_endpoint") == "http://object-store:9000"
                and bucket.get("internal_endpoint_path_style") is True
                and "internalEndpoint" not in bucket and "internalEndpointPathStyle" not in bucket):
            bucket["internalEndpoint"] = bucket.pop("internal_endpoint")
            bucket["internalEndpointPathStyle"] = bucket.pop("internal_endpoint_path_style")
            changed = True
    if changed:
        replace_config(path, config)


def replace_config(path, config):
    with tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False) as out:
        json.dump(config, out, ensure_ascii=False, indent=2)
    replacement = Path(out.name)
    replacement.chmod(stat.S_IMODE(path.stat().st_mode))
    replacement.replace(path)


CORE_SERVICES = ("audit", "safe", "user", "tenant", "iam")
EXTENDED_SERVICES = (
    "analysis", "crdt", "device", "im", "notify", "ontology", "rag", "rtc", "stat", "subscription", "wechat", "workflow",
    "shared-ai", "shared-approval", "shared-calendar", "shared-comment", "shared-content", "shared-elearning", "shared-facility",
    "shared-frontend", "shared-member", "shared-operations", "shared-payment", "shared-resource", "shared-task",
)
PROJECT_EXTENDED_SERVICES = ("notify", "shared-payment", "shared-task")
REDIS_OVERRIDE_EXTENDED_SERVICES = ("ontology", "subscription", "shared-ai", "shared-member")


def strip_legacy_project(path):
    """移除旧版自动写入但服务严格 extra 解码不再接受的顶层 project 字段，并归一化 static 旧键名。"""
    if not path.is_file():
        return
    content = path.read_text()
    if not content.lstrip().startswith("{"):
        return
    config = json.loads(content)
    extra = config.get("extra")
    if not isinstance(extra, dict):
        return
    changed = False
    if extra.get("project") == "oipivot-local":
        del extra["project"]
        changed = True
    bucket = extra.get("storage", {}).get("platform", {}).get("bucket") if isinstance(extra.get("storage"), dict) else None
    if isinstance(bucket, dict):
        for old_key, new_key in (("internal_endpoint", "internalEndpoint"),
                                 ("internal_endpoint_path_style", "internalEndpointPathStyle")):
            if old_key in bucket and new_key not in bucket:
                bucket[new_key] = bucket.pop(old_key)
                changed = True
    if not changed:
        return
    with tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False) as out:
        json.dump(config, out, ensure_ascii=False, indent=2)
    replacement = Path(out.name)
    replacement.chmod(stat.S_IMODE(path.stat().st_mode))
    replacement.replace(path)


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
        if name in ("wechat", "shared-member"):
            files.append("fields.json")
        if name == "shared-member":
            files.append("password.pem")
        groups[f"extended/{name}"] = files
    invalid = []
    has_core_root = (root / "db-root").is_file()
    for group, files in groups.items():
        folder = root / group
        if not folder.exists() and (not has_volumes or (group.startswith("extended/") and has_core_root)):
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
