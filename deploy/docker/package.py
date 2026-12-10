#!/usr/bin/env python3
"""从当前检出和 SWR 镜像生成无源码 Docker 部署包，供本机和流水线调用。"""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

import yaml

here = Path(__file__).resolve().parent
repo = here.parents[1]
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--tag", default="dev", help="所有后端镜像的共同标签")
parser.add_argument("--registry", default="registry.cn-gdgz1.ctyun.cn/zhixingdx")
parser.add_argument("--output", type=Path, default=repo / "out/oipivot-docker.tar.gz")
parser.add_argument("--pull", action="store_true", help="打包已有标签前也从仓库刷新")
args = parser.parse_args()
args.output = args.output.resolve()


def digest(name):
    repository = f"{args.registry}/{name}"
    image = f"{repository}:{args.tag}"
    inspect = ["docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image]
    if args.pull or subprocess.run(inspect, capture_output=True).returncode:
        subprocess.run(["docker", "pull", "--platform", "linux/amd64", image], check=True)
    refs = json.loads(subprocess.check_output(inspect))
    result = next((r for r in refs if r.startswith(repository + "@sha256:")), None)
    if not result:
        raise SystemExit(f"{image} 缺少 SWR digest，请使用 --pull 重新打包")
    return result


args.output.parent.mkdir(parents=True, exist_ok=True)
with tempfile.TemporaryDirectory(dir=args.output.parent) as tmp:
    root = Path(tmp) / "oipivot-docker"
    for folder, files in {
        "base": "compose.yaml compose.domain.yaml start.sh domain.sh domain.py init-local.py state.py login.example.yaml manage-auth.yaml manage-audit.yaml manage-notify.yaml nginx.conf paas-trial.yaml platform-menu.yaml safe-manage.yaml tenant-iam.yaml user-hydra.yaml",
        "paas": "compose.yaml trial.yaml collector.yaml temporal-dynamic.yaml temporal-schema.sh",
        "tenant-web": "compose.yaml compose.domain.yaml start.sh nginx.conf.template domain.conf.template .env.example",
    }.items():
        (root / folder).mkdir(parents=True)
        for file in files.split():
            shutil.copy2(here / folder / file, root / folder)
    (root / "base/.env.example").write_text("PLATFORM_PORT=8002\n")
    for filename in ["README.md", "backup.py"]:
        shutil.copy2(here / filename, root / filename)
    # 锁定公开发布的前后端镜像。部署包只携带配置，不需要实现仓和前端工具链。
    files = [root / "base/compose.yaml", root / "tenant-web/compose.yaml"]
    templates = {path: yaml.safe_load(path.read_text()) for path in files}
    prefix = "${OIPIVOT_REGISTRY:-registry.cn-gdgz1.ctyun.cn/zhixingdx}/"
    services = [service for doc in templates.values() for service in doc["services"].values()
                if service.get("image", "").startswith(prefix)]
    names = sorted({service["image"][len(prefix):].split(":", 1)[0] for service in services})
    with ThreadPoolExecutor(max_workers=4) as pool:
        images = dict(zip(names, pool.map(digest, names)))
    for service in services:
        name = service["image"][len(prefix):].split(":", 1)[0]
        service.update(image=images[name], pull_policy="missing")
    for path, doc in templates.items():
        doc.pop("x-service", None)
        path.write_text(yaml.safe_dump(doc, sort_keys=False, allow_unicode=True))
    archive = Path(tmp) / "package.tar.gz"
    with tarfile.open(archive, "w:gz") as tar:
        tar.add(root, arcname=root.name)
    archive.replace(args.output)
print(args.output)
