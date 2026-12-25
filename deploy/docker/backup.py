#!/usr/bin/env python3
"""离线备份与恢复部署目录和当前项目实际使用的命名卷。"""
import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import uuid
from pathlib import Path

ROOT = Path(__file__).resolve().parent
sys.path.insert(0, str(ROOT / "base"))
from state import check_material, existing_volumes, layout, prepare_audit_events


def docker(*args):
    return subprocess.check_output(["docker", *args], text=True).splitlines()


def checksum(file):
    digest = hashlib.sha256()
    with file.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def transfer(volume, image, archive, restore=False):
    switches = ["-xpf", "-"] if restore else ["-cpf", "-", "."]
    with archive.open("rb" if restore else "wb") as stream:
        subprocess.run(["docker", "run", "--rm", "-i", "--network", "none", "--platform", "linux/amd64",
                        "--entrypoint", "tar", "-v", volume + ":/volume" + ("" if restore else ":ro"),
                        image, "-C", "/volume", *switches],
                       stdin=stream if restore else subprocess.DEVNULL,
                       stdout=None if restore else stream, check=True)


def volume_bytes(volume, image):
    # 用实际打包镜像的 GNU tar 统计逻辑大小，避免 du 低估稀疏文件与大量小文件。
    output = subprocess.check_output([
        "docker", "run", "--rm", "--network", "none", "--read-only", "--platform", "linux/amd64",
        "--entrypoint", "tar", "-e", "LC_ALL=C", "-v", volume + ":/volume:ro", image,
        "-C", "/volume", "--totals", "-cpf", "/dev/null", ".",
    ], text=True, stderr=subprocess.STDOUT)
    match = re.search(r"^Total bytes written: (\d+)", output, re.MULTILINE)
    if not match:
        raise SystemExit(f"无法估算卷 {volume} 的备份大小。")
    return int(match[1])


def config_bytes(path, name):
    if not path.exists() or name == "state/browser":
        return 0
    size = path.lstat().st_size + 4096
    if path.is_dir() and not path.is_symlink():
        size += sum(config_bytes(child, f"{name}/{child.name}") for child in path.iterdir())
    return size


def check_capacity(parent, sources, volumes, image):
    total = sum(volume_bytes(volume, image) for volume in volumes)
    total += sum(config_bytes(path, name) for path, name in sources)
    # 预留元数据、文件系统分配差异和备份期间其他写入的余量。
    required = total + max(1 << 30, total // 10)
    free = shutil.disk_usage(parent).free
    if free < required:
        raise SystemExit(f"备份目标空间不足，含余量需 {required} 字节，可用 {free} 字节。请换用独立备份盘。")


def volume_created(volume):
    # 只读取创建时间，避免输出挂载凭据。
    try:
        return docker("volume", "inspect", "-f", "{{.CreatedAt}}", volume)[0]
    except subprocess.CalledProcessError:
        raise SystemExit(f"无法确认数据卷 {volume}，已停止备份。") from None


def stopped_volumes(project, volumes):
    present = existing_volumes(volumes)
    if not present:
        raise SystemExit("未找到当前项目的数据卷，已停止备份。")
    running = docker("ps", "-q", "--filter", "label=com.docker.compose.project=" + project)
    if running or any(docker("ps", "-q", "--filter", "volume=" + v) for v in present.values()):
        raise SystemExit("请先停止本项目和正在使用这些卷的容器，再执行冷备份。")
    return present, {v: volume_created(v) for v in present.values()}


def backup(dest):
    local, project, volumes, image = layout()
    tenant_state = ROOT / "tenant-web/.local"
    if dest.exists() or any(p in dest.parents for p in (local, tenant_state)) or not local.is_dir():
        raise SystemExit("请选择全新的备份路径，并确认当前项目已有配置和数据卷。")
    present, stamps = stopped_volumes(project, volumes)
    check_material(local, True)

    changed = "冷备份期间数据卷发生变更，已停止备份。"

    def recheck():
        if stopped_volumes(project, volumes) != (present, stamps):
            raise SystemExit(changed)

    def checked_volumes():
        # docker run -v 会自动新建缺失的卷，长时间扫描其他卷后要在挂载前再确认。
        for key, volume in present.items():
            if volume_created(volume) != stamps[volume]:
                raise SystemExit(changed)
            yield key, volume

    sources = [(local, "state"), (ROOT / "base/.env.local", "base.env"),
               (ROOT / "tenant-web/.env.local", "tenant.env"), (tenant_state, "tenant-state")]
    check_capacity(dest.parent, sources, (v for _, v in checked_volumes()), image)
    recheck()
    with tempfile.TemporaryDirectory(dir=dest.parent) as temp:
        stage = Path(temp) / "backup"
        stage.mkdir()
        def config_entry(entry):
            # 历史说明把专用浏览器配置放在凭据目录，浏览器会话不随部署交付。
            if entry.name == "state/browser":
                return None
            if not (entry.isfile() or entry.isdir()):
                raise SystemExit(f"配置包含无法恢复的文件类型：{entry.name}")
            return entry

        with tarfile.open(stage / "config.tar.gz", "w:gz") as archive:
            for path, name in sources:
                if path.exists():
                    archive.add(path, arcname=name, filter=config_entry)
        for key, volume in checked_volumes():
            transfer(volume, image, stage / (key + ".tar"))
        recheck()
        manifest = {"format": 1, "project": project, "volumes": sorted(present),
                    "sha256": {p.name: checksum(p) for p in stage.iterdir()}}
        (stage / "manifest.json").write_text(json.dumps(manifest, indent=2))
        stage.rename(dest)
    print(f"已备份 {len(present)} 个卷和本地配置到 {dest}")


def restore(source):
    manifest = json.loads((source / "manifest.json").read_text())
    _, _, available, _ = layout()
    keys = manifest["volumes"]
    if manifest["format"] != 1 or not keys or not set(keys) <= available.keys():
        raise SystemExit("备份版本或卷清单与部署包不匹配。")
    for name in ["config.tar.gz", *(k + ".tar" for k in keys)]:
        if manifest["sha256"][name] != checksum(source / name):
            raise SystemExit(f"备份校验失败：{name}")
    with tempfile.TemporaryDirectory(dir=ROOT) as temp:
        stage = Path(temp)
        with tarfile.open(source / "config.tar.gz") as archive:
            for entry in archive:
                if not (entry.isfile() or entry.isdir()) or not (stage / entry.name).resolve().is_relative_to(stage):
                    raise SystemExit("配置归档包含非普通文件或越界路径。")
            archive.extractall(stage)
        local, project, volumes, image = layout(stage / "base.env" if (stage / "base.env").exists() else None)
        files = [(stage / "state", local), (stage / "base.env", ROOT / "base/.env.local"),
                 (stage / "tenant.env", ROOT / "tenant-web/.env.local"), (stage / "tenant-state", ROOT / "tenant-web/.local")]
        check_material(stage / "state", True)
        if any(dst.exists() for _, dst in files) or existing_volumes(volumes) or docker(
                "ps", "-aq", "--filter", "label=com.docker.compose.project=" + project):
            raise SystemExit("请恢复到新的部署目录及空 Compose 项目；目标已有配置、容器或卷。")
        # 跨主机恢复时，归档中的数字属主可能与当前 Docker 映射不同。
        prepare_audit_events(stage / "state", image)
        # 本次恢复独占的新卷才允许回滚，保留其他项目和并发操作的文件。
        attempt = uuid.uuid4().hex
        created = []
        moved = []
        try:
            for key in keys:
                volume = volumes[key]
                docker("volume", "create", "--label", "com.docker.compose.project=" + project,
                       "--label", "com.docker.compose.volume=" + key,
                       "--label", "oipivot.restore=" + attempt, volume)
                owner = docker("volume", "inspect", "-f", '{{index .Labels "oipivot.restore"}}', volume)
                if owner != [attempt]:
                    raise SystemExit(f"目标卷 {volume} 已由其他操作创建，已停止恢复。")
                created.append(volume)
                transfer(volume, image, source / (key + ".tar"), restore=True)
            for src, dst in files:
                if src.exists():
                    dst.parent.mkdir(parents=True, exist_ok=True)
                    if dst.exists():
                        raise SystemExit(f"目标路径 {dst} 已由其他操作创建。")
                    shutil.move(str(src), str(dst))
                    moved.append((src, dst))
        except BaseException:
            for src, dst in reversed(moved):
                shutil.move(str(dst), str(src))
            for volume in reversed(created):
                subprocess.run(["docker", "volume", "rm", volume], check=False)
            raise
    print(f"已恢复项目 {project} 的配置和 {len(keys)} 个卷。")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["backup", "restore"])
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    (backup if args.action == "backup" else restore)(args.directory.resolve())
