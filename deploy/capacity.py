#!/usr/bin/env python3
"""独立容量巡检。只输出容量与服务标识，0 正常或提醒，1 告警，2 覆盖不完整。"""

import argparse
import json
import os
import subprocess
import tempfile
import time
from pathlib import Path

GIB = 1 << 30
DAY = 86400
CHECK_ERRORS = (
    ValueError,
    KeyError,
    TypeError,
    IndexError,
    AttributeError,
    OSError,
    subprocess.SubprocessError,
)
HISTORY_FORMAT = "oipivot-capacity-v1"


def run(*cmd):
    return subprocess.check_output(cmd, text=True, stderr=subprocess.PIPE, timeout=30)


def run_json(*cmd):
    return json.loads(run(*cmd))


class Report:
    def __init__(self, min_free=0):
        self.lines = []
        self.samples = {}
        self.min_free = min_free
        self.code = 0

    def note(self, message, code=0):
        self.lines.append(message)
        self.code = max(self.code, code)

    def unknown(self, name):
        self.note(f"[未知] {name} 无有效指标，请检查配置、权限和采集状态", 2)

    def disk(self, name, capacity, free, inode=False):
        if not capacity or free is None or not 0 <= free <= capacity:
            self.unknown(name)
            return
        used = 100 * (capacity - free) / capacity
        levels = ((90, "紧急"), (85, "严重"), (80, "告警"), (70, "提醒"))
        label = next((level for threshold, level in levels if used >= threshold), "正常")
        if not inode and free < self.min_free and used < 80:
            label = "余量不足"
        name += " inode" if inode else " 数据"
        size = str(free) if inode else f"{free / GIB:.2f} GiB"
        self.note(f"[{label}] {name} 占用 {used:.1f}% 剩余 {size}", int(label not in ("正常", "提醒")))
        self.samples[name] = [capacity, free]

    def forecast(self, path, now):
        # 每个目标单独保留最近七天的小时样本。换盘扩容或长时间断采后重新积累基线。
        if path.is_symlink():
            raise ValueError("不覆盖符号链接")
        series = {}
        if path.exists():
            data = json.loads(path.read_text())
            if data["format"] != HISTORY_FORMAT or not isinstance(data["samples"], dict):
                raise ValueError("历史文件格式异常")
            for name, values in data["samples"].items():
                recent = [s for s in values if 0 <= now - s[0] <= 7 * DAY]
                if recent:
                    series[name] = recent
        for name, (total, free) in self.samples.items():
            history = series.get(name, [])
            if history and (history[-1][1] != total or not 0 <= now - history[-1][0] <= DAY):
                history = []
            if history:
                start, _, initial = history[0]
                if now - start >= 6 * 3600 and initial > free:
                    hours = free * (now - start) / (initial - free) / 3600
                    if hours <= 168:
                        level = "紧急" if hours <= 24 else "告警"
                        self.note(f"[{level}] {name} 按净增长趋势预计 {hours:.1f} 小时耗尽", 1)
            if not history or now - history[-1][0] >= 3600:
                history.append([now, total, free])
            series[name] = history
        if not self.samples:
            return
        tmp = tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False)
        try:
            with tmp:
                json.dump({"format": HISTORY_FORMAT, "samples": series}, tmp)
            os.replace(tmp.name, path)
        finally:
            Path(tmp.name).unlink(missing_ok=True)


def df_values(text):
    fields = text.strip().splitlines()[-1].split() if text.strip() else []
    if len(fields) < 6:
        raise ValueError("df 输出不完整")
    return int(fields[1]), int(fields[3])


def backups(report, root):
    # 只统计直接下级完整归档的大小，清单内容不能用于访问目录外的路径。
    entries = []
    for folder in root.iterdir():
        manifest = folder / "manifest.json"
        if folder.is_symlink() or manifest.is_symlink() or not manifest.is_file():
            continue
        try:
            data = json.loads(manifest.read_text())
            if data["format"] != 1 or not isinstance(data["volumes"], list) or not data["volumes"]:
                raise ValueError("备份版本或卷清单错误")
            names = {"config.tar.gz", *(key + ".tar" for key in data["volumes"])}
            if names != set(data["sha256"]):
                raise ValueError("备份文件清单不完整")
            size = 0
            for name in names:
                archive = folder / name
                if Path(name).name != name or archive.is_symlink() or not archive.is_file():
                    raise ValueError("归档文件缺失或越界")
                length = archive.stat().st_size
                if not length:
                    raise ValueError("空归档")
                size += length
            entries.append((manifest.stat().st_mtime, size))
        except CHECK_ERRORS:
            report.unknown(str(folder) + " 备份清单或文件")
    if not entries:
        report.unknown(str(root) + " 未找到可统计的备份")
        return
    latest, size = max(entries)
    total = sum(item[1] for item in entries)
    age = (time.time() - latest) / DAY
    report.note(f"{root} 备份 {len(entries)} 份，共 {total / GIB:.2f} GiB，最新清单距今 {age:.1f} 天")
    stats = os.statvfs(root)
    if stats.f_bavail * stats.f_frsize < size + max(GIB, size // 10):
        report.note(f"[告警] {root} 余量不足以再写入最近一份等量备份及安全余量", 1)


def inventory(report):
    rows = run("docker", "system", "df", "--format", "{{json .}}").splitlines()
    if not rows:
        report.unknown("Docker 空间明细")
    for row in rows:
        entry = json.loads(row)
        report.note(
            f"Docker {entry['Type']} 共 {entry['TotalCount']} 项，占用 {entry['Size']}，引擎估计可回收 {entry['Reclaimable']}"
        )


def check_mysql(report, name, container):
    # 不把凭据传回宿主或放在命令行。仅查询服务器参数和文件大小。
    sql = """export MYSQL_PWD="$(cat /run/db-root)"
mysql -uroot -NB -e 'SELECT @@log_bin,@@binlog_expire_logs_auto_purge,@@binlog_expire_logs_seconds'
"""
    cmd = ("docker", "exec", container, "sh", "-ec")
    enabled, purge, seconds = map(int, run(*cmd, sql).split())
    if not enabled:
        report.note(f"[提示] {name} 未启用 binlog，请核对恢复要求")
        return
    logs = run(
        *cmd,
        """export MYSQL_PWD="$(cat /run/db-root)"
mysql -uroot -NB -e 'SHOW BINARY LOGS'""",
    )
    size = sum(int(line.split()[1]) for line in logs.splitlines())
    report.note(f"{name} binlog {size / GIB:.2f} GiB，过期窗口 {seconds / 86400:g} 天")
    if not purge or not seconds:
        report.note(f"[告警] {name} 未启用自动过期，须核对外部归档及清理策略", 1)


def docker(report, project):
    targets = {
        "mysql": "/var/lib/mysql",
        "identity-mysql": "/var/lib/mysql",
        "object-store": "/data",
        "redis": "/data",
        "identity-redis": "/data",
        "engagement-redis": "/data",
        "openim-mongo": "/data/db",
        "openim-kafka": "/var/lib/kafka/data",
        "openim-redis": "/data",
        "openim-minio": "/data",
        "openim-etcd": "/volume",
    }
    rows = run(
        "docker",
        "ps",
        "--filter",
        "label=com.docker.compose.project=" + project,
        "--format",
        '{{.ID}} {{.Label "com.docker.compose.service"}}',
    )
    seen = set()
    bounded = 0
    for row in rows.splitlines():
        container, service = row.split()
        name = f"{project}/{service}"
        seen.add(service)
        try:
            driver = run(
                "docker",
                "inspect",
                "--format",
                '{{.HostConfig.LogConfig.Type}} {{with .HostConfig.LogConfig.Config}}'
                '{{or (index . "max-size") "-1"}} {{index . "max-file"}}{{end}}',
                container,
            )
            options = driver.split()
            if options == ["json-file", "20m", "5"]:
                bounded += 1
            elif options[0] == "json-file" and (len(options) == 1 or options[1] == "-1"):
                report.note(f"[告警] {name} 容器日志不限大小", 1)
            else:
                report.note(f"[提示] {name} 使用自定义日志策略，请核实本地缓存上限")
        except CHECK_ERRORS:
            report.unknown(name + " 日志驱动")
        if service not in targets:
            continue
        try:
            for flag, scale in (("-Pk", 1024), ("-Pi", 1)):
                total, free = df_values(run("docker", "exec", container, "df", flag, targets[service]))
                if not total and scale == 1:
                    report.note(f"[提示] {name} 底层文件系统未提供 inode 总数")
                    continue
                report.disk(name, total * scale, free * scale, inode=scale == 1)
        except CHECK_ERRORS:
            report.unknown(name + " 数据盘")
        if service in ("mysql", "identity-mysql"):
            try:
                check_mysql(report, name, container)
            except CHECK_ERRORS:
                report.unknown(name + " binlog")
    if seen:
        report.note(f"{project} 运行中 {len(rows.splitlines())} 个容器，{bounded} 个符合 20m × 5 轮转配置")
    if not seen.intersection(targets):
        report.unknown(project + " 数据容器")
    stopped = run(
        "docker",
        "ps",
        "-a",
        "--filter",
        "label=com.docker.compose.project=" + project,
        "--format",
        '{{.Label "com.docker.compose.service"}}',
    )
    for service in sorted((set(stopped.splitlines()) & targets.keys()) - seen):
        report.unknown(project + "/" + service + " 未运行")


def kubernetes(report, kubeconfig, namespaces):
    cmd = ("kubectl", "--kubeconfig", kubeconfig, "--request-timeout=20s", "get")
    nodes = run_json(*cmd, "nodes", "-o", "json")["items"]
    if not nodes:
        report.unknown("节点清单")
    claims = set()
    for ns in namespaces:
        try:
            pvcs = run_json(*cmd, "pvc", "-n", ns, "-o", "json")["items"]
            if not pvcs:
                report.unknown(ns + " 未找到 PVC")
            for pvc in pvcs:
                claims.add((ns, pvc["metadata"]["name"]))
        except CHECK_ERRORS:
            report.unknown(ns + " PVC 清单")

    def check(name, fs):
        report.disk(name, fs.get("capacityBytes"), fs.get("availableBytes"))
        if fs.get("inodes"):
            report.disk(name, fs["inodes"], fs.get("inodesFree"), True)
        else:
            report.note(f"[提示] {name} 未提供 inode 总数")

    found = set()
    for node in nodes:
        name = node["metadata"]["name"]
        conditions = (node.get("status") or {}).get("conditions") or []
        pressure = next((d.get("status") for d in conditions if d.get("type") == "DiskPressure"), None)
        if pressure == "True":
            report.note(f"[紧急] {name} DiskPressure", 1)
        elif pressure != "False":
            report.unknown(name + " DiskPressure")
        try:
            stats = run_json(*cmd, "--raw", f"/api/v1/nodes/{name}/proxy/stats/summary")
            node_stats = stats.get("node") or {}
            check(name + "/nodefs", node_stats.get("fs") or {})
            for key in ("imageFs", "containerFs"):
                fs = (node_stats.get("runtime") or {}).get(key)
                if fs:
                    check(name + "/" + key, fs)
            # 同一节点多个 Pod 可共享用量。跨节点挂载可能上报不同水位，逐节点保留样本。
            mounted = set()
            for pod in stats.get("pods", []):
                for vol in pod.get("volume", []):
                    ref = vol.get("pvcRef")
                    if ref and (ref["namespace"], ref["name"]) in claims:
                        key = (ref["namespace"], ref["name"])
                        if key not in mounted:
                            check("/".join(key) + "@" + name, vol)
                            mounted.add(key)
                            found.add(key)
        except CHECK_ERRORS:
            report.unknown(name + " kubelet")
    for key in sorted(claims - found):
        report.unknown("/".join(key) + " 未挂载或存储驱动未上报用量")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project", action="append", default=[], help="Docker Compose 项目，可重复")
    parser.add_argument(
        "--inventory", action="store_true", help="汇总当前 Docker 引擎的镜像、卷、容器和构建缓存"
    )
    parser.add_argument(
        "--backup-dir", type=Path, action="append", default=[], help="冷备份根目录，每份备份单独一个子目录"
    )
    parser.add_argument(
        "--path", type=Path, action="append", default=[], help="宿主、工作或备份盘目录，可重复"
    )
    parser.add_argument("--kubeconfig", help="显式指定目标集群，采集节点与指定命名空间的 PVC")
    parser.add_argument("--namespace", action="append", default=[])
    parser.add_argument("--history", type=Path, help="当前巡检范围独用的小时样本文件")
    parser.add_argument("--min-free-gib", type=int, default=0)
    args = parser.parse_args()
    if (
        not (args.path or args.project or args.kubeconfig or args.inventory or args.backup_dir)
        or args.min_free_gib < 0
    ):
        parser.error("请指定巡检目标和非负空间下限")
    if bool(args.kubeconfig) != bool(args.namespace):
        parser.error("--kubeconfig 和 --namespace 需要同时指定")
    report = Report(args.min_free_gib * GIB)
    for path in dict.fromkeys(args.path + args.backup_dir):
        try:
            s = os.statvfs(path)
            report.disk(str(path), s.f_blocks * s.f_frsize, s.f_bavail * s.f_frsize)
            if s.f_files:
                report.disk(str(path), s.f_files, s.f_favail, True)
        except OSError:
            report.unknown(str(path))
    for path in args.backup_dir:
        try:
            backups(report, path)
        except CHECK_ERRORS:
            report.unknown(str(path) + " 备份目录")
    if args.inventory:
        try:
            inventory(report)
        except CHECK_ERRORS:
            report.unknown("Docker 空间明细")
    for project in args.project:
        try:
            docker(report, project)
        except CHECK_ERRORS:
            report.unknown(project)
    if args.kubeconfig:
        try:
            kubernetes(report, args.kubeconfig, args.namespace)
        except CHECK_ERRORS:
            report.unknown("Kubernetes 清单")
    if args.history:
        try:
            report.forecast(args.history, int(time.time()))
        except CHECK_ERRORS:
            report.unknown("历史样本")
    print(*report.lines, sep="\n")
    return report.code


if __name__ == "__main__":
    raise SystemExit(main())
