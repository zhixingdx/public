"""为已选本地域名准备本机解析、门户证书和公开地址覆盖配置。"""
import json
from pathlib import Path
import re
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import time


def domain_names(domain):
    labels = domain.split(".")
    valid_label = r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?"
    if (len("platform." + domain) > 253 or len(labels) < 2 or not labels[-1][:1].isalpha()
            or not all(re.fullmatch(valid_label, part) for part in labels)):
        raise SystemExit("OIPIVOT_LOCAL_DOMAIN 需要小写完整域名，例如 local.example.test。")
    return [domain, "platform." + domain]


def resolves_locally(host):
    try:
        return {r[4][0] for r in socket.getaddrinfo(host, 443, type=socket.SOCK_STREAM)} == {"127.0.0.1"}
    except socket.gaierror:
        return False


def ensure_hosts(hosts):
    missing = [h for h in hosts if not resolves_locally(h)]
    if not missing:
        return
    entries = [line.partition("#")[0].lower().split() for line in Path("/etc/hosts").read_text().splitlines()]
    for host in missing:
        if any(host in row[1:] and row[0] != "127.0.0.1" for row in entries):
            raise SystemExit(f"/etc/hosts 已有 {host} 的其他地址，请先核对。")
    add = [h for h in missing if not any(h in row[1:] for row in entries)]
    if add:
        line = "127.0.0.1 " + " ".join(add) + " # OIPivot local Docker"
        if sys.platform == "darwin" and not sys.stdin.isatty():
            # 管理员授权仅用于追加已校验的域名与刷新系统 DNS。
            cmd = f"echo >> /etc/hosts && echo '{line}' >> /etc/hosts && /usr/bin/dscacheutil -flushcache && /usr/bin/killall -HUP mDNSResponder"
            subprocess.run(["osascript", "-e", "do shell script " + json.dumps(cmd) + " with administrator privileges"], check=True, stdout=subprocess.DEVNULL)
        else:
            subprocess.run(["sudo", "tee", "-a", "/etc/hosts"], input=f"\n{line}\n", text=True, stdout=subprocess.DEVNULL, check=True)
    for _ in range(10):
        if all(resolves_locally(h) for h in hosts):
            return
        time.sleep(0.3)
    raise SystemExit("请检查系统 DNS 或代理，两个调试域名均须解析到 127.0.0.1。")


def ensure_cert(folder, hosts):
    subprocess.run(["mkcert", "-install"], check=True, stdout=sys.stderr)
    ca = Path(subprocess.check_output(["mkcert", "-CAROOT"], text=True).strip()) / "rootCA.pem"
    folder.mkdir(exist_ok=True)
    cert = folder / "cert.pem"
    key = folder / "key.pem"
    ca_copy = folder / "rootCA.pem"
    trusted = ca_copy.is_file() and ca_copy.read_bytes() == ca.read_bytes()
    if trusted and cert.is_file() and key.is_file():
        chain = subprocess.run(["openssl", "verify", "-CAfile", ca, cert], capture_output=True)
        details = subprocess.run(["openssl", "x509", "-in", cert, "-noout", "-text", "-checkend", "2592000"],
                                 capture_output=True, text=True)
        names = set(re.findall(r"DNS:([a-zA-Z0-9.-]+)", details.stdout))
        if chain.returncode == details.returncode == 0 and set(hosts + ["localhost"]) <= names:
            try:
                ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER).load_cert_chain(cert, key, password="")
            except ssl.SSLError:
                pass
            else:
                return
    with tempfile.TemporaryDirectory(dir=folder) as tmp:
        stage = Path(tmp)
        subprocess.run(["mkcert", "-cert-file", stage / cert.name, "-key-file", stage / key.name,
                        "localhost", "127.0.0.1", *hosts], check=True, stdout=sys.stderr)
        shutil.copyfile(ca, stage / "rootCA.pem")
        for name in ([cert.name, key.name] if trusted else [cert.name, key.name, "rootCA.pem"]):
            (stage / name).chmod(0o600 if name == key.name else 0o644)
            (stage / name).replace(folder / name)


def settings(path):
    data = path.read_text()
    try:
        return json.loads(data)["extra"]
    except json.JSONDecodeError:
        try:
            import yaml
        except ImportError:
            raise SystemExit(f"读取自定义 YAML 需要 PyYAML：{path}")
        return yaml.safe_load(data)["extra"]


def configure(root, domain):
    hosts = domain_names(domain)
    folder = root / "domains" / domain
    folder.mkdir(parents=True, exist_ok=True)
    ensure_hosts(hosts)
    ensure_cert(folder / "tls", hosts)
    tenant, platform = ["https://" + h for h in hosts]
    extended = root / "extended"
    crdt = settings(extended / "crdt/config.yaml")["crdt"]
    ai = settings(extended / "shared-ai/config.yaml")
    resource = settings(extended / "shared-resource/config.yaml")
    files = {
        "static": {"storage": {"platform": {"bucket": {"endpoint": platform}}}},
        "project": {"filePublicOrigin": platform, "fileInternalOrigin": "http://object-store:9000"},
        "crdt": {"crdt": {"allowedOrigins": list(dict.fromkeys([*crdt.get("allowedOrigins", []), tenant, platform]))}},
        "ai": {"publicBaseURL": tenant, "trustedAttachmentURLPrefixes": list(dict.fromkeys(
            [*ai.get("trustedAttachmentURLPrefixes", []), platform + "/platform-files"]))},
        "resource": {"noteWebSocketURL": "wss://" + domain + "/api/base/crdt/portal/ws",
                     "trustedStorageHosts": list(dict.fromkeys([*resource.get("trustedStorageHosts", []), hosts[1]]))},
    }
    for name, extra in files.items():
        path = folder / (name + ".yaml")
        content = json.dumps({"extra": extra}, ensure_ascii=False, indent=2) + "\n"
        if not path.exists() or path.read_text() != content:
            path.write_text(content)
            path.chmod(0o644)
