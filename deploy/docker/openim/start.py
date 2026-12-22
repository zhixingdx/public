#!/usr/bin/env python3
"""启动固定版本的本地 OpenIM，保留既有宿主配置和各服务凭据。"""
import argparse
import ipaddress
import json
import os
import re
import secrets
import subprocess
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
LOCAL = HERE / ".local"
BASE = Path(os.getenv("OIPIVOT_LOCAL_DIR", HERE.parent / "base/.local")).resolve()
IM_CONFIG = BASE / "extended/im/config.yaml"
WEB_CONFIG = BASE / "tenant-web/env.json"
ENV = LOCAL / "secrets.env"
NETWORK = os.getenv("OIPIVOT_NETWORK", "oipivot-base_default")
COMPOSE = ["docker", "compose", "--env-file", str(ENV)]


def output(*cmd):
    return subprocess.check_output(cmd, cwd=HERE, text=True).strip()


def container(service):
    ids = output("docker", "ps", "-q", "--filter", "network=" + NETWORK,
                 "--filter", "label=com.docker.compose.service=" + service).splitlines()
    if len(ids) != 1:
        raise SystemExit(f"请先启动 {NETWORK} 上的 {service}。")
    return ids[0]


def credentials():
    LOCAL.mkdir(mode=0o700, exist_ok=True)
    if ENV.is_symlink() or LOCAL.is_symlink():
        raise SystemExit("本地密钥目录和文件不能是符号链接。")
    LOCAL.chmod(0o700)
    if not ENV.exists():
        if output("docker", "volume", "ls", "-q", "--filter", "label=com.docker.compose.project=oipivot-openim"):
            raise SystemExit("检测到已有 OpenIM 数据卷，请恢复同一环境的 .local/secrets.env。")
        with ENV.open("x") as stream:
            for key in ("SECRET", "REDIS_PASSWORD", "MONGO_PASSWORD", "MONGO_ROOT", "MINIO_PASSWORD"):
                stream.write(f"OPENIM_{key}={secrets.token_hex(24)}\n")
    ENV.chmod(0o600)
    values = dict(line.split("=", 1) for line in ENV.read_text().splitlines() if line)
    if any(key in os.environ and os.environ[key] != value for key, value in values.items()):
        raise SystemExit("当前终端的 OpenIM 环境变量与本地密钥不一致。")
    return values


def save(path, data):
    # 宿主与服务以非 root 身份读取挂载的文件，私有父目录仅允许当前用户访问。
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as stream:
        json.dump(data, stream, indent=2, ensure_ascii=False)
        stream.write("\n")
    os.chmod(stream.name, 0o444)
    os.replace(stream.name, path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--invitation-service", help="获准向本单位发送邀请并核实投递的业务服务 ID")
    args = parser.parse_args()
    if args.invitation_service and (args.invitation_service == "base-im" or not re.fullmatch(r"[a-z][a-z0-9-]{1,30}", args.invitation_service)):
        parser.error("服务 ID 无效")
    os.umask(0o077)
    im, web = container("base-im"), container("tenant-web")
    for cid, path in ((im, IM_CONFIG), (web, WEB_CONFIG.parent)):
        mounts = json.loads(output("docker", "inspect", "-f", "{{json .Mounts}}", cid))
        if not any(Path(m["Source"]).resolve() == path.resolve() for m in mounts):
            raise SystemExit("当前挂载与本地配置路径不一致，请检查 OIPIVOT_LOCAL_DIR。")
    config = json.loads(IM_CONFIG.read_text())
    env = json.loads(WEB_CONFIG.read_text()) if WEB_CONFIG.is_file() else {}
    extra = config.setdefault("extra", {})
    extensions = env.setdefault("extensions", {})
    supplied = credentials()
    vendor = dict(apiAddress="http://openim-api:10002", env="local", adminUserID="imAdmin",
                  secret=supplied["OPENIM_SECRET"])
    addresses = dict(api="/openim/api", wss="/openim/ws")
    if extra.get("openim", vendor) != vendor or extensions.get("openIM", addresses) != addresses:
        raise SystemExit("检测到不同的 OpenIM 配置，已保留原部署。")
    moderation = dict(enabled=True, listenAddr="0.0.0.0:13018", scene="live")
    if "im_moderation" in extra:
        current = extra["im_moderation"]
        if "openim" not in extra or current != dict(moderation, allowedCIDRs=current.get("allowedCIDRs")):
            raise SystemExit("检测到已有的回调策略，已保留原配置。")
    subprocess.run([*COMPOSE, "up", "-d", "--wait", "--wait-timeout", "180"], cwd=HERE, check=True)
    # 只信任负责发信校验的 RPC 实例。容器重建后重新解析地址。
    gateway = container("openim-rpc-msg")
    networks = json.loads(output("docker", "inspect", "-f", "{{json .NetworkSettings.Networks}}", gateway))
    peer = ipaddress.IPv4Address(networks[NETWORK]["IPAddress"])
    extra["openim"] = vendor
    extra["im_moderation"] = dict(moderation, allowedCIDRs=[f"{peer}/32"])
    callers = set(extra.get("notifyCallers", [])) | {"shared-approval", "shared-task", "shared-project"}
    if args.invitation_service:
        callers.add(args.invitation_service)
        extra["notificationReaders"] = sorted(set(extra.get("notificationReaders", [])) | {args.invitation_service})
    extra["notifyCallers"] = sorted(callers)
    extensions["openIM"] = addresses
    save(IM_CONFIG, config)
    save(WEB_CONFIG, env)
    subprocess.run(["docker", "restart", im, web], check=True)
    print("已启用工作台同源 OpenIM。请使用员工身份访问 /workspace/notice。")


if __name__ == "__main__":
    main()
