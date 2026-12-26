"""解析当前 Compose 的真实卷名与挂载，启动和冷备份共用。"""
import base64
import json
import os
import re
import secrets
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
        # 直接运行 init-local.py 时也以 Compose 最终选择为准。
        for name in ("cart", "promotion"):
            if f"shared-{name}" in config["services"]:
                os.environ[f"OIPIVOT_{name.upper()}_PROFILE"] = "extended"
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


VIDEO_PROCESSOR = {"code": "video_compose", "version": "1.0.0", "title": "视频片段合成",
                   "category": "video", "implementation": "builtin/ffmpeg-compose-v1",
                   "maxAttempts": 1, "maxTimeoutSeconds": 1800}
DEVICE_VIDEO_POLICY = {"callerService": "base-device", "allowedProfileCodes": ["platform-files"],
                       "allowedTargetPrefixes": ["video-compose"], "allowedOperationCodes": ["video_compose"],
                       "maxSourceBytes": 2147483648, "maxConcurrentTasks": 2, "requestsPerMinute": 60}


def read_local_config(path):
    # 初始化文件为 JSON。用户自行维护的 YAML 或符号链接由部署者管理。
    if path.is_symlink() or not path.is_file():
        return {}
    try:
        config = json.loads(path.read_text())
    except json.JSONDecodeError:
        return {}
    return config if isinstance(config, dict) else {}


def upgrade_artifact_seeds(path):
    # 仅升级旧版生成的两份默认清单，自定义处理器和授权仍由部署者维护。
    config = read_local_config(path)
    extra = config.get("extra")
    if not isinstance(extra, dict):
        return
    previous = {"callerService": "base-static", "allowedProfileCodes": ["platform-files"],
                "allowedTargetPrefixes": ["tenants"], "allowedOperationCodes": ["transfer"]}
    current = (extra.get("initProcessors"), extra.get("initCallerPolicies"))
    if current not in [
        ({"data": [TRANSFER_PROCESSOR]}, {"data": [previous]}),
        ({"data": [TRANSFER_PROCESSOR, REMOTE_TRANSFER_PROCESSOR]}, {"data": [STATIC_TRANSFER_POLICY]}),
    ]:
        return
    extra["initProcessors"] = {"data": [TRANSFER_PROCESSOR, REMOTE_TRANSFER_PROCESSOR, VIDEO_PROCESSOR]}
    extra["initCallerPolicies"] = {"data": [STATIC_TRANSFER_POLICY, DEVICE_VIDEO_POLICY]}
    replace_config(path, config)


def upgrade_local_service_config(path):
    config = read_local_config(path)
    extra = config.get("extra")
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
    "analysis", "crdt", "device", "im", "notify", "ontology", "knowledge", "model", "eval", "rtc", "stat", "subscription", "wechat", "workflow",
    "shared-ai", "shared-approval", "shared-assessment", "shared-calendar", "shared-aftersale", "shared-invoice", "shared-finance", "shared-cart", "shared-promotion", "shared-catalog", "shared-comment", "shared-content", "shared-elearning", "shared-facility",
    "shared-frontend", "shared-fulfillment", "shared-inventory", "shared-member", "shared-operations", "shared-payment", "shared-project", "shared-resource", "shared-studio", "shared-task", "shared-trade",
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


FIELD_KEY_SERVICES = ("eval", "wechat", "shared-member", "shared-assessment", "shared-ai")


def create_field_keys(path):
    """仅在私有临时目录或新服务目录中初始化，禁止覆盖已有字段密钥。"""
    def key():
        return base64.b64encode(secrets.token_bytes(32)).decode()

    with path.open("x") as out:
        json.dump({"active": "v1", "encryption": {"v1": key()}, "index": key()}, out)
    path.chmod(0o444)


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
        if name in FIELD_KEY_SERVICES:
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

def local_watch_step(status, prepare_id, activate_id):
    """只恢复本机首次开通的操作。已由人工排空的路由不能自动激活。"""
    state = status["bootstrapState"]
    if state in ("ABSENT", "PREPARED"):
        return "prepare"
    gate = status["global"]
    if state == "FINALIZED":
        if gate.get("mode") == "ACTIVE" and not status["mixed"]:
            return "ready"
        if gate.get("operation_id") == prepare_id and gate.get("epoch") == "0" and gate.get("mode") == "DRAINING":
            return "prepare"
        if gate.get("operation_id") == activate_id and gate.get("epoch") == "1" and gate.get("mode") == "ACTIVE":
            return "activate"
    raise SystemExit("参与度路由不在本机首次开通流程中，请检查 /engagement-control -action status")


def local_watch_policy():
    """仅限本机和镜像验收的独立 Redis 与 MySQL 拓扑。"""
    return {'enabled': True,
            'routeVersion': 'v1',
            'shardCount': 4,
            'redis': {'mode': 'STANDALONE',
                      'nonProductionSharedRedisForTestOnly': True,
                      'addrs': ['engagement-redis:6379'],
                      'dialTimeoutMS': 1000,
                      'readTimeoutMS': 1000,
                      'writeTimeoutMS': 1000,
                      'poolSizePerPod': 8,
                      'clockVerificationMaxOpenConnsPerPod': 1,
                      'approvedMaxConnectionsPerNode': 100},
            'databasePool': {'maxOpenConnsPerPod': 10,
                             'maxIdleConnsPerPod': 5,
                             'connMaxLifetimeSeconds': 60,
                             'admissionTimeoutMS': 1000,
                             'openMaxConcurrentPerPod': 2,
                             'consumerMaxConcurrentPerPod': 2,
                             'criticalRecoveryMaxConcurrentPerPod': 1,
                             'retentionCleanupMaxConcurrentPerPod': 1,
                             'verificationMaxOpenConnsPerPod': 1,
                             'verificationConnectTimeoutMS': 3000,
                             'verificationQueryTimeoutMS': 3000,
                             'approvedTotalMaxOpenConnsPerPod': 100},
            'principalAuthorities': [{'name': 'shared-member', 'subjectKind': 'ACCOUNT'},
                                     {'name': 'base-iam', 'subjectKind': 'ACCOUNT'}],
            'policies': [{'service': 'shared-elearning',
                          'action': 'lesson-watch',
                          'version': 'v1',
                          'active': True,
                          'allowAnonymous': False,
                          'allowedPrincipalAuthorities': ['shared-member', 'base-iam'],
                          'heartbeatMS': 15000,
                          'maxGapMS': 30000,
                          'idleMS': 90000,
                          'maxSessionMS': 28800000,
                          'maxAuthorizationLeaseMS': 3600000,
                          'maxSegmentMS': 300000,
                          'concurrencyScope': 'IDENTITY_ACTION'}],
            'state': {'sessionRetryRetentionMS': 600000,
                      'openReceiptMinRetentionMS': 900000,
                      'openReceiptCleanupMaxLagMS': 60000,
                      'openTombstoneCleanupMaxLagMS': 60000,
                      'pendingRecoveryMS': 300000,
                      'pendingRecoveryBatchSize': 100,
                      'pendingRecoveryLeaseMS': 30000,
                      'pendingRecoveryMaxRunSeconds': 5,
                      'reconcileMaxIntervalMS': 10000,
                      'quotaMarkerRetentionMS': 1200000,
                      'markerCleanupMaxLagMS': 60000,
                      'cleanupReceiptRetentionMS': 60000,
                      'maxSequenceGap': 1000},
            'consumer': {'batchSize': 100,
                         'shardWorkers': 2,
                         'sessionParallelismPerShard': 2,
                         'leaseMS': 30000,
                         'heartbeatMS': 10000,
                         'reclaimIdleMS': 60000,
                         'checkpointRecoveryMaxLagMS': 60000,
                         'streamTrimMaxLagMS': 60000},
            'query': {'timeoutMS': 1000, 'maxConcurrentPerPod': 2},
            'durability': {'requiredLocalAOFFsyncs': 1,
                           'requiredReplicaAOFFsyncs': 0,
                           'approvedEligibleReplicaCountPerMaster': 0,
                           'aofACKTimeoutMS': 1000,
                           'requireAOF': True,
                           'appendFsyncMode': 'ALWAYS',
                           'noAppendFsyncOnRewrite': False,
                           'maxObservedFsyncP99MS': 100,
                           'redisMaxmemoryPolicy': 'NOEVICTION',
                           'approvedMaxmemoryBytesPerMaster': 1073741824,
                           'minRedisMemoryHeadroomBytes': 1048576,
                           'clockSourceEvidenceDigest': 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
                           'maxRedisClockSkewMS': 100,
                           'maxRedisClockDriftPPM': 100,
                           'redisClockQuantizationMS': 1,
                           'redisClockGuardMaxDelayMS': 100,
                           'redisClockProbeIntervalMS': 1000,
                           'redisClockProbeTimeoutMS': 500,
                           'redisClockProbeMaxRTTMS': 100,
                           'redisClockProofMaxAgeMS': 3000,
                           'mysqlDurabilityProvider': 'TEST_STANDALONE_UNSAFE',
                           'nonProductionStandaloneMySQLForTestOnly': True,
                           'mysqlStandaloneServerUUID': '',
                           'mysqlStandaloneEndpointIdentity': 'tcp(mysql:3306)/stat',
                           'mysqlTransactionTimeoutMS': 2000,
                           'mysqlInnodbFlushLogAtTrxCommit': 1,
                           'mysqlSyncBinlog': 1,
                           'mysqlLogReplicaUpdates': True},
            'mysqlCapacity': {'approvedPrimaryStorageBytes': 1073741824,
                              'approvedPerMemberStorageBytes': 1073741824,
                              'approvedMaxConnectionsPerMember': 151,
                              'minStorageHeadroomBasisPoints': 1000,
                              'binlogRetentionHours': 24,
                              'backupScratchBytes': 1048576,
                              'cleanupThroughputSafetyPermille': 1200},
            'backpressure': {'measure': 'UNTRIMMED_STREAM_EVENTS_AND_BYTES',
                             'softEventsPerShard': 100,
                             'hardEventsPerShard': 200,
                             'controlReserveEventsPerShard': 50,
                             'streamSoftBytesPerShard': 1048576,
                             'streamHardBytesPerShard': 2097152,
                             'controlReserveStreamBytesPerShard': 524288,
                             'durabilitySoftOpsPerSecondPerShard': 100,
                             'durabilityHardOpsPerSecondPerShard': 200,
                             'controlReserveDurabilityOpsPerSecondPerShard': 50,
                             'durabilityBurstOpsPerShard': 200,
                             'poisonMaxBlockMS': 1000,
                             'auxiliarySoftBytesPerShard': 1048576,
                             'auxiliaryHardBytesPerShard': 2097152,
                             'controlReserveAuxiliaryBytesPerShard': 524288,
                             'approvedFixedOverheadBytesPerMaster': 1048576,
                             'maxSingleAtomicGrowthBytes': 65536},
            'admission': {'openRatePerSecond': 50,
                          'openBurst': 100,
                          'openPreAdmissionLeaseMS': 20000,
                          'openPreAdmissionRecoveryMaxLagMS': 60000,
                          'maxInflightOpensPerTenantServiceShard': 100,
                          'operationRatePerSecond': 500,
                          'operationBurst': 1000,
                          'externalRecoveryRatePerSecond': 50,
                          'externalRecoveryBurst': 100,
                          'maxActiveSessionsPerTenantServiceShard': 1000,
                          'maxOutstandingEventsPerTenantServiceShard': 1000,
                          'maxControlOutstandingEventsPerTenantServiceShard': 100,
                          'admissionStateIdleRetentionMS': 30000},
            'retention': {'ledgerRetentionDays': 7,
                          'evidenceRetentionDays': 30,
                          'progressRetentionDays': 365,
                          'repairAuditRetentionDays': 30,
                          'controlAuditRetentionDays': 365,
                          'cleanupSafetyDelayHours': 24,
                          'cleanupBatchSize': 100,
                          'cleanupMaxRunSeconds': 5}}
