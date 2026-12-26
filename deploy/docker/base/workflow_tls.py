"""为本机 Compose 和隔离验收按用途签发独立的测试证书。"""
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
    prepare_identities(root, identities, "Workflow")


def prepare_eval_tls(root):
    """评测执行端使用独立信任根，不能借用模型或知识库凭据。"""
    prepare_identities(root, {
        "eval-server-tls": ("base-eval", "DNS:base-eval", "serverAuth"),
        "eval-client-tls": ("shared-ai", "URI:spiffe://oipivot.local/service/shared-ai", "clientAuth"),
    }, "Eval")


def prepare_model_tls(root):
    """推理与点数分别建立信任域，增配时无需轮换知识库等已有证书。"""
    prepare_identities(root, {
        "model-server-tls": ("base-model", "DNS:base-model", "serverAuth"),
        "model-client-tls": ("shared-ai", "URI:spiffe://oipivot.local/service/shared-ai", "clientAuth"),
    }, "Model")
    prepare_identities(root, {
        "credits-server-tls": ("base-subscription", "DNS:base-subscription", "serverAuth"),
        "credits-client-tls": ("base-model", "URI:spiffe://oipivot.local/service/base-model", "clientAuth"),
    }, "Credits")


def prepare_knowledge_tls(root):
    """单独签发知识库运行证书，只向各服务挂载自己的叶证书和公开信任根。"""
    directory = root / "knowledge-tls"
    directory.mkdir(mode=0o700, exist_ok=True)
    identities = {}
    for service in ("base-knowledge", "base-workflow", "shared-ai", "shared-studio"):
        san = f"DNS:{service},URI:spiffe://oipivot.local/service/{service}"
        usage = {"shared-ai": "clientAuth", "base-workflow": "serverAuth"}.get(service, "clientAuth,serverAuth")
        identities[service] = (service, san, usage)
    prepare_identities(directory, identities, "Knowledge")


def prepare_project_ai_tls(root):
    """项目问答与原单核验使用同一对服务身份，和模型、知识库分别签发。"""
    directory = root / "project-ai-tls"
    directory.mkdir(mode=0o700, exist_ok=True)
    prepare_identities(directory, {
        service: (service, f"DNS:{service},URI:spiffe://oipivot.local/service/{service}", "clientAuth,serverAuth")
        for service in ("shared-ai", "shared-project")
    }, "Project AI")


def prepare_payment_tls(root, *, finance=False):
    """支付独立签发服务端身份。交易接入后只追加双方的公开信任根。"""
    directory = root / "commerce-tls"
    directory.mkdir(mode=0o700, exist_ok=True)
    prepare_identities(directory, {
        "payment-server-tls": ("base-payment", "DNS:base-payment", "serverAuth"),
    }, "Payment")
    trade = directory / "trade-client-tls"
    trade_ca = b""
    if trade.exists():
        trade_ca = (trade / "ca.pem").read_bytes()
        servers = trade_ca + (directory / "payment-server-tls/ca.pem").read_bytes()
        _write_public_ca(directory, trade / "servers.pem", servers)
    prepare_finance_client(directory, "payment", finance, additional_ca=trade_ca)


def prepare_trade_tls(root, *, finance=False):
    """与审批分开签发本地电商开发证书，不向容器暴露签发私钥。"""
    directory = root / "commerce-tls"
    directory.mkdir(mode=0o700, exist_ok=True)
    prepare_identities(directory, {
        "catalog-server-tls": ("shared-catalog", "DNS:shared-catalog", "serverAuth"),
        "trade-client-tls": ("shared-trade", "URI:spiffe://oipivot.local/service/shared-trade", "clientAuth"),
    }, "Trade")
    prepare_payment_tls(root, finance=finance)


def prepare_catalog_clients(root, *, fulfillment=False, cart=None, promotion=None, invoice=None, finance=None):
    """库存、履约、购物车和营销访问目录各自签发，不扩展支付的信任范围。"""
    directory = root / "commerce-tls"
    clients = [directory / "inventory-client-tls"]
    prepare_identities(directory, {
        "inventory-client-tls": ("shared-inventory", "URI:spiffe://oipivot.local/service/shared-inventory", "clientAuth"),
    }, "Inventory")
    # 重跑单端初始化也要保留已开通的身份，不能用后一次调用覆盖另一方的 CA。
    worker = directory / "fulfillment-client-tls"
    if fulfillment or worker.exists():
        prepare_identities(directory, {
            worker.name: ("shared-fulfillment", "URI:spiffe://oipivot.local/service/shared-fulfillment", "clientAuth"),
        }, "Fulfillment Scope")
        clients.append(worker)
    # 未指定时独立联验沿用原选择，显式关闭只移出信任根，保留已签发的本机凭据。
    for name, enabled, label in (("cart", cart, "Cart"), ("promotion", promotion, "Promotion"), ("invoice", invoice, "Invoice"),
                                  ("finance", finance, "Finance Catalog")):
        client = directory / f"{name}-client-tls"
        if enabled or (enabled is None and client.exists()):
            prepare_identities(directory, {
                client.name: (f"shared-{name}", f"URI:spiffe://oipivot.local/service/shared-{name}", "clientAuth"),
            }, label)
            clients.append(client)
    _add_workload_trust(directory, directory / "catalog-server-tls", clients, "catalog-ca.pem")


def _add_workload_trust(directory, server, clients, server_ca_file, *, additional_ca=b""):
    """只交换公开信任根，按调用方清单一次生成服务端信任文件。"""
    server_ca = (server / "ca.pem").read_bytes()
    bundle = server_ca + additional_ca + b"".join((client / "ca.pem").read_bytes() for client in clients)
    for client in clients:
        _write_public_ca(directory, client / server_ca_file, server_ca)
    _write_public_ca(directory, server / "clients.pem", bundle)


def _write_public_ca(directory, path, data):
    if path.exists() and path.read_bytes() == data:
        return
    with tempfile.TemporaryDirectory(dir=directory) as staging:
        tmp = Path(staging) / path.name
        tmp.write_bytes(data)
        tmp.chmod(0o444)
        tmp.replace(path)


def prepare_finance_client(directory, name, enabled, *, additional_ca=b""):
    """财务取数使用独立身份，只与指定来源交换信任根。"""
    client = directory / f"{name}-finance-tls"
    peers = []
    if enabled or client.exists():
        prepare_identities(directory, {
            client.name: ("shared-finance", "URI:spiffe://oipivot.local/service/shared-finance", "clientAuth"),
        }, "Finance " + name)
        peers.append(client)
    _add_workload_trust(directory, directory / f"{name}-server-tls", peers, f"{name}-ca.pem", additional_ca=additional_ca)


def prepare_invoice_server(root, *, finance=False):
    prepare_identities(root, {
        "invoice-server-tls": ("shared-invoice", "DNS:shared-invoice", "serverAuth"),
    }, "Invoice Server")
    prepare_finance_client(root, "invoice", finance)


def prepare_return_tls(root, *, finance=False):
    """售后与发票分开签发访问交易原单的专用身份。"""
    prepare_identities(root, {
        "trade-server-tls": ("shared-trade", "DNS:shared-trade", "serverAuth"),
        "trade-invoice-tls": ("shared-invoice", "URI:spiffe://oipivot.local/service/shared-invoice", "clientAuth"),
        "trade-aftersale-tls": ("shared-aftersale", "URI:spiffe://oipivot.local/service/shared-aftersale", "clientAuth"),
    }, "Trade Returns")
    prepare_finance_client(root, "trade", finance)


def prepare_checkout_tls(root, service):
    """交易访问购物车和营销各用专属证书，不共享信任根。"""
    label = {"cart": "Cart Selection", "promotion": "Promotion Reservation"}[service]
    prepare_identities(root, {
        f"{service}-server-tls": (f"shared-{service}", f"DNS:shared-{service}", "serverAuth"),
        f"{service}-trade-tls": ("shared-trade", "URI:spiffe://oipivot.local/service/shared-trade", "clientAuth"),
    }, label)


def prepare_stock_server_tls(root):
    """交易预留使用独立信任根，新增内网入口不重签库存访问目录或交易支付的身份。"""
    prepare_identities(root, {
        "inventory-server-tls": ("shared-inventory", "DNS:shared-inventory", "serverAuth"),
        "inventory-trade-tls": ("shared-trade", "URI:spiffe://oipivot.local/service/shared-trade", "clientAuth"),
    }, "Stock")
    prepare_identities(root, {
        "inventory-fulfillment-tls": ("shared-fulfillment", "URI:spiffe://oipivot.local/service/shared-fulfillment", "clientAuth"),
    }, "Shipment")
    _add_workload_trust(root, root / "inventory-server-tls", [root / "inventory-fulfillment-tls"], "inventory-ca.pem")


def prepare_fulfillment_tls(root, *, finance=False):
    """履约单独签发，原目录与支付的证书和信任范围不变。"""
    prepare_identities(root, {
        "fulfillment-server-tls": ("shared-fulfillment", "DNS:shared-fulfillment", "serverAuth"),
        "fulfillment-client-tls": ("shared-trade", "URI:spiffe://oipivot.local/service/shared-trade", "clientAuth"),
    }, "Fulfillment")
    # 默认只信交易。增配财务不替换原证书，例行初始化也不能丢失已配的信任链。
    reader = root / "fulfillment-finance-tls"
    clients = []
    if finance or reader.exists():
        prepare_identities(root, {
            reader.name: ("shared-finance", "URI:spiffe://oipivot.local/service/shared-finance", "clientAuth"),
        }, "Fulfillment Finance")
        clients.append(reader)
    _add_workload_trust(root, root / "fulfillment-server-tls", clients, "fulfillment-ca.pem")


def prepare_subscription_tls(root):
    """仅三个商业调用方可接入独立监听器。普通期限核验、支付、交易和履约均不共用信任根。"""
    identities = {
        "subscription-server-tls": ("base-subscription", "DNS:base-subscription", "serverAuth"),
    }
    for name in ("catalog", "trade", "fulfillment"):
        service = f"shared-{name}"
        identities[f"subscription-{name}-tls"] = (service, f"URI:spiffe://oipivot.local/service/{service}", "clientAuth")
    prepare_identities(root, identities, "Subscription")


def prepare_identities(root, identities, purpose):
    if any((root / name).exists() for name in identities):
        for name in identities:
            for filename in ("key.pem", "cert.pem", "ca.pem"):
                path = root / name / filename
                if not path.is_file() or not path.stat().st_size:
                    raise RuntimeError(f"{purpose} 双向证书材料不完整，请先核对 {path}")
        return

    # CA 私钥只在签发期间存在。宿主机上的上级目录为私有，非 root 容器分别只读挂载自己的叶证书目录。
    with tempfile.TemporaryDirectory(dir=root) as staging:
        tmp = Path(staging)

        def openssl(*args):
            subprocess.run(["openssl", *args], check=True, cwd=tmp, stdout=subprocess.DEVNULL)

        key = ["-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes"]
        openssl("req", "-x509", *key, "-days", "825", "-subj", f"/CN=OIPivot Local {purpose}",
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
