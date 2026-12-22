"""为本机 Compose 和隔离验收签发工作流服务端与审批客户端的专用测试证书。"""
from pathlib import Path
import secrets
import shutil
import subprocess
import sys
import tempfile


def prepare_workflow_tls(root, *, test_namespaces=False):
    identities = {
        "workflow-server-tls": ("base-workflow", "DNS:base-workflow", "serverAuth"),
        "workflow-client-tls": ("shared-approval", "URI:spiffe://oipivot.local/service/shared-approval", "clientAuth"),
    }
    if test_namespaces:
        # 仅隔离验收签发同一 CA、同名账号、不同命名空间的两张证书。
        for name, namespace in (("workflow-client-tls", "approved"), ("workflow-other-tls", "other")):
            identities[name] = ("shared-approval", f"URI:spiffe://oipivot.local/ns/{namespace}/sa/shared-approval", "clientAuth")
    if any((root / name).exists() for name in identities):
        for name in identities:
            for filename in ("key.pem", "cert.pem", "ca.pem"):
                path = root / name / filename
                if not path.is_file() or not path.stat().st_size:
                    raise RuntimeError(f"工作流双向证书材料不完整，请先核对 {path}")
        return

    # CA 私钥只在签发期间存在。宿主机上的上级目录为私有，非 root 容器分别只读挂载自己的叶证书目录。
    with tempfile.TemporaryDirectory(dir=root) as staging:
        tmp = Path(staging)

        def openssl(*args):
            subprocess.run(["openssl", *args], check=True, cwd=tmp, stdout=subprocess.DEVNULL)

        key = ["-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes"]
        openssl("req", "-x509", *key, "-days", "825", "-subj", "/CN=OIPivot Local Workflow",
                "-keyout", "ca.key", "-out", "ca.pem", "-addext", "basicConstraints=critical,CA:TRUE")
        for name, (service, san, usage) in identities.items():
            folder = tmp / name
            folder.mkdir()
            openssl("req", "-new", *key, "-subj", "/CN=" + service,
                    "-keyout", folder / "key.pem", "-out", "request")
            (tmp / "ext").write_text(f"basicConstraints=CA:FALSE\nsubjectAltName={san}\nextendedKeyUsage={usage}\n")
            openssl("x509", "-req", "-in", "request", "-CA", "ca.pem", "-CAkey", "ca.key",
                    "-set_serial", "0x" + secrets.token_hex(16), "-days", "825", "-extfile", "ext",
                    "-out", folder / "cert.pem")
            shutil.copyfile(tmp / "ca.pem", folder / "ca.pem")
            folder.chmod(0o755)
            for path in folder.iterdir():
                path.chmod(0o444)
        for name in identities:
            (tmp / name).rename(root / name)


if __name__ == "__main__":
    prepare_workflow_tls(Path(sys.argv[1]).resolve(), test_namespaces=sys.argv[2:] == ["--test-namespaces"])
