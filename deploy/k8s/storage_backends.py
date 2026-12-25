#!/usr/bin/env python3
"""按目标读取现有端点。退出码 0 正常，1 告警，2 信息不足。"""
import argparse
import base64
import http.client
import json
import re
import ssl
import subprocess
from decimal import Decimal
from pathlib import Path
from urllib.parse import urlsplit


def require(condition):
    if not condition:
        raise ValueError("巡检数据不完整")


def minimum_free(value, total):
    # 百分比和小数表示已用比例，字节水位表示剩余空间。
    match = re.fullmatch(r"(\d+(?:\.\d+)?)(%|[kmgtp]?b)?", value.lower())
    require(match)
    number, unit = Decimal(match[1]), match[2]
    if unit and unit != "%":
        return number * 1024 ** ("b", "kb", "mb", "gb", "tb", "pb").index(unit)
    ratio = number / 100 if unit == "%" else number
    require(0 < ratio <= 1)
    return (1 - ratio) * total


def write_blocks(blocks):
    require(isinstance(blocks, dict) and blocks.keys() <= {"global", "indices"})
    groups = [blocks.get("global", {}), *blocks.get("indices", {}).values()]
    count = 0
    for group in groups:
        for block in group.values():
            levels = block["levels"]
            require(isinstance(levels, list) and levels and
                    set(levels) <= {"read", "write", "metadata_read", "metadata_write", "create_index"})
            count += bool({"write", "metadata_write", "create_index"}.intersection(levels))
    return count


def check_search(settings, stats, state):
    values = {**settings["defaults"], **settings["persistent"], **settings["transient"]}
    prefix = "cluster.routing.allocation.disk."
    enabled = values[prefix + "threshold_enabled"]
    require(str(enabled).lower() in ("true", "false"))
    levels = ("low", "high", "flood_stage")
    limits = [str(values[prefix + "watermark." + k]) for k in levels]
    counts, nodes = stats["_nodes"], stats["nodes"]
    require(all(type(counts[key]) is int for key in ("failed", "total", "successful")))
    require(counts["failed"] == 0 and counts["total"] == counts["successful"] == len(nodes) > 0)
    worst, max_used = 0, 0
    for node in nodes.values():
        paths = node["fs"]["data"]
        require(isinstance(paths, list) and paths)
        for disk in paths:
            total, free = disk["total_in_bytes"], disk["available_in_bytes"]
            require(type(total) is int and type(free) is int and total > 0 and 0 <= free <= total)
            thresholds = [minimum_free(value, total) for value in limits]
            require(thresholds[0] >= thresholds[1] >= thresholds[2] >= 0)
            worst = max(worst, sum(free <= threshold for threshold in thresholds))
            max_used = max(max_used, (total - free) * 100 / total)
    blocked = write_blocks(state["blocks"])
    active = str(enabled).lower() == "true"
    status = f"已触及 {levels[worst-1]}" if worst else "未触及水位"
    summary = (f"OpenSearch 共 {len(nodes)} 节点，最高占用 {max_used:.1f}%，"
               f"磁盘水位检查{'启用' if active else '已关闭'}，低/高/洪泛水位 {' / '.join(limits)}，"
               f"{status}，写入相关阻塞 {blocked} 处")
    return bool(worst or blocked or not active), summary


def opensearch(args):
    endpoint = urlsplit(args.url)
    require(endpoint.scheme == "https" and endpoint.hostname and endpoint.username is None
            and endpoint.path in ("", "/") and not endpoint.query and not endpoint.fragment)
    auth = args.auth_file.read_text(encoding="utf-8").rstrip("\r\n")
    user, _, password = auth.partition(":")
    require(user and password and "\n" not in auth and "\r" not in auth)
    headers = {"Authorization": "Basic " + base64.b64encode(auth.encode()).decode()}
    context = ssl.create_default_context(cafile=args.ca_file)
    client = http.client.HTTPSConnection(endpoint.hostname, endpoint.port, timeout=10, context=context)

    def get(path):
        client.request("GET", path, headers=headers)
        response = client.getresponse()
        require(response.status == 200)
        data = json.loads(response.read())
        require(isinstance(data, dict) and "error" not in data and not data.get("timed_out"))
        return data

    try:
        return check_search(get("/_cluster/settings?include_defaults=true&flat_settings=true"),
                            get("/_nodes/stats/fs"), get("/_cluster/state/blocks"))
    finally:
        client.close()


def temporal(args):
    require(args.retention_days > 0 and re.fullmatch(r"[\w.-]+:\d+", args.address) and args.namespace)
    command = ["temporal", "operator", "namespace", "describe", "--address", args.address,
               "--namespace", args.namespace, "--output", "json", "--command-timeout", "10s"]
    data = json.loads(subprocess.check_output(command, timeout=15, stderr=subprocess.PIPE))
    info = data["namespaceInfo"]
    require(info["name"] == args.namespace and info["state"] == "NAMESPACE_STATE_REGISTERED")
    ttl = data["config"]["workflowExecutionRetentionTtl"]
    require(re.fullmatch(r"[1-9]\d*s", ttl))
    seconds = int(ttl[:-1])
    return seconds != args.retention_days * 86400, (
        f"Temporal 已关闭工作流历史保留 {seconds / 86400:g} 天，预期 {args.retention_days} 天")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    targets = parser.add_subparsers(dest="target", required=True)
    search = targets.add_parser("opensearch")
    search.add_argument("--url", required=True, help="OpenSearch HTTPS 地址，不含凭据")
    search.add_argument("--ca-file", help="私有 CA 公钥证书路径")
    search.add_argument("--auth-file", type=Path, required=True, help="只读账号的凭据文件")
    history = targets.add_parser("temporal")
    history.add_argument("--address", required=True, help="Temporal gRPC 地址 host:port")
    history.add_argument("--namespace", default="default")
    history.add_argument("--retention-days", type=int, default=30)
    args = parser.parse_args(argv)
    try:
        alarm, message = opensearch(args) if args.target == "opensearch" else temporal(args)
    except (OSError, subprocess.SubprocessError, http.client.HTTPException, ValueError,
            KeyError, TypeError, AttributeError, ArithmeticError):
        # 服务错误和 CLI 标准错误可能回显认证信息，不转发原始响应。
        print(f"[未知] {args.target} 无有效巡检结果，请核对端点、权限、配置和指标完整性")
        return 2
    print(f"[{'告警' if alarm else '正常'}] {message}")
    return int(alarm)


if __name__ == "__main__":
    raise SystemExit(main())
