#!/usr/bin/env python3
"""本地开发与验收辅助：按影响面更新本机容器与宿主产物、查看运行版本、准备四类身份测试账号。

遵循主工作区约定：只操作 OIPivot 自身的 Compose 项目（默认 oipivot-base），绝不停止或修改其他项目的容器、库或卷；
终端不输出明文口令、令牌或连接串。

用法（仓库根）：
  make local-status [FORMAT=markdown] [TARGET=origin/dev]
  make local-apply  [SERVICES=shared-payment] [PROJECTS=tenant-web] [DRY_RUN=1] [ALL=1]
  make local-restore [SERVICES=shared-payment] [PROJECTS=tenant-web] [DRY_RUN=1]
  make local-seed   [CLEAN=1] [DRY_RUN=1]
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys

BASE_DIR = Path(__file__).resolve().parent
TENANT_WEB_DIR = BASE_DIR.parent / "tenant-web"
ROOT = BASE_DIR.parents[2]
OPS = ["go", "run", "-mod=readonly", "./cli/oipivot"]
MAX_AUTO_IMAGES = 5

# 所有 SonyflakeID 主键列均为 VARCHAR(15)，种子主键统一控制在 15 字节以内。
SEED_ACCOUNTS = (
    {"key": "platform_admin", "identity": "平台员工（管理员）", "tenant_id": "1000", "login": "local-platform-admin",
     "staff_id": "lcl-plat-admin", "admin": True, "db": "platform", "purpose": "平台管理台主路径"},
    {"key": "platform_viewer", "identity": "平台员工（无权对照）", "tenant_id": "1000", "login": "local-platform-viewer",
     "staff_id": "lcl-plat-deny", "admin": False, "db": "platform", "purpose": "平台管理接口拒绝路径"},
    {"key": "tenant_a_admin", "identity": "租户员工（华东管理员）", "tenant_id": "tw-local-east", "login": "local-east-admin",
     "user_id": "lcl-usr-east", "staff_id": "tw-admin-east", "admin": True, "db": "tenant", "purpose": "租户 A 管理与工作台主路径"},
    {"key": "tenant_a_staff_unpriv", "identity": "租户员工（华东无权对照）", "tenant_id": "tw-local-east", "login": "workspace-demo",
     "user_id": "tw-demo-user", "staff_id": "tw-demo-east", "admin": False, "db": "tenant", "purpose": "同租户无权限员工拒绝路径"},
    {"key": "tenant_b_admin", "identity": "租户员工（西部管理员）", "tenant_id": "tw-local-west", "login": "local-west-admin",
     "user_id": "lcl-usr-west", "staff_id": "tw-admin-west", "admin": True, "db": "tenant", "purpose": "跨租户越权拒绝路径"},
    {"key": "tenant_a_member", "identity": "租户使用者（华东成员）", "tenant_id": "tw-local-east", "login": "member-east",
     "member_id": "lcl-mbr-east", "identities": (("lcl-id-east1", "student", "华东学员"), ("lcl-id-east2", "creator", "华东创作者")),
     "auth_id": "lcl-auth-east", "db": "member", "purpose": "成员 Portal 主路径与身份切换"},
    {"key": "tenant_b_member", "identity": "租户使用者（西部成员）", "tenant_id": "tw-local-west", "login": "member-west",
     "member_id": "lcl-mbr-west", "identities": (("lcl-id-west1", "student", "西部学员"),),
     "auth_id": "lcl-auth-west", "db": "member", "purpose": "成员跨租户越权拒绝路径"},
)


def parse_csv(raw):
    if not raw:
        return []
    return [item for part in raw.replace(",", " ").split() if (item := part.strip())]


def pbkdf2_verifier(password, salt=None):
    salt = salt or secrets.token_bytes(16)
    digest = hashlib.pbkdf2_hmac("sha256", password.encode("utf-8"), salt, 600000)
    encode = lambda b: base64.b64encode(b).decode("ascii").rstrip("=")
    return f"pbkdf2-sha256$600000${encode(salt)}${encode(digest)}"


def service_override_yaml(container_name, image):
    return f"services:\n  {container_name}:\n    image: {image}\n    pull_policy: never\n"


def host_override_yaml(container_name, dist_dir):
    quoted = json.dumps(f"{dist_dir}:/usr/share/nginx/html:ro")
    return f"services:\n  {container_name}:\n    volumes:\n      - {quoted}\n"


def select_apply_targets(plan_data, services_arg, projects_arg, allow_all=False):
    services = parse_csv(services_arg) if services_arg else list(plan_data.get("images", []))
    projects = parse_csv(projects_arg) if projects_arg else list(plan_data.get("projects", []))
    if not services_arg and len(services) > MAX_AUTO_IMAGES and not allow_all:
        raise ValueError(
            f"工作区变更触发了 {len(services)} 个服务镜像（常见于公共模块或工具链改动）。"
            f"为避免误全量构建，请用 SERVICES=base-xxx 指定目标，或显式传 ALL=1。"
        )
    return services, projects


def run_capture(cmd, cwd=ROOT, env=None, check=True):
    merged = {**os.environ, "GOWORK": "off"}
    if env:
        merged.update(env)
    return subprocess.run(cmd, cwd=cwd, env=merged, check=check, capture_output=True, text=True)


def plan_local(target):
    res = run_capture([*OPS, "plan", "local", "--target", target])
    return json.loads(res.stdout)


def git_summary():
    branch = run_capture(["git", "branch", "--show-current"], check=False).stdout.strip() or "HEAD"
    head = run_capture(["git", "rev-parse", "--short=10", "HEAD"]).stdout.strip()
    dirty = bool(run_capture(["git", "status", "--porcelain"]).stdout.strip())
    return branch, head, dirty


def base_compose_cmd(include_tenant_web=False):
    env_file = BASE_DIR / (".env.local" if (BASE_DIR / ".env.local").is_file() else ".env.example")
    cmd = ["docker", "compose", "--env-file", str(env_file)]
    if include_tenant_web:
        tw_env = TENANT_WEB_DIR / (".env.local" if (TENANT_WEB_DIR / ".env.local").is_file() else ".env.example")
        cmd.extend(["--env-file", str(tw_env)])
    cmd.extend(["-f", str(BASE_DIR / "compose.yaml")])
    if include_tenant_web:
        cmd.extend(["-f", str(TENANT_WEB_DIR / "compose.yaml")])
    env_out = run_capture([*cmd, "config", "--no-env-resolution", "--environment"], cwd=BASE_DIR).stdout
    env = dict(line.split("=", 1) for line in env_out.splitlines() if "=" in line)
    mode = env.get("TENANT_VALIDITY_MODE") or "local"
    if mode == "disabled":
        cmd.extend(["-f", str(BASE_DIR / "compose.lite.yaml")])
    elif mode == "header":
        cmd.extend(["-f", str(BASE_DIR / "compose.tenant-validity.jwt.yaml")])
    elif mode != "local":
        raise SystemExit("TENANT_VALIDITY_MODE 仅支持 local、header 或 disabled")
    domain = env.get("OIPIVOT_LOCAL_DOMAIN", "").strip()
    if domain:
        cmd.extend(["-f", str(BASE_DIR / "compose.domain.yaml")])
        if include_tenant_web:
            cmd.extend(["-f", str(TENANT_WEB_DIR / "compose.domain.yaml")])
    return cmd, domain


def local_dir_path():
    res = run_capture(["python3", str(BASE_DIR / "init-local.py"), "--print-dir"], cwd=BASE_DIR, check=False)
    if res.returncode == 0 and res.stdout.strip():
        return Path(res.stdout.strip())
    return BASE_DIR / ".local"


def inspect_image_id(ref):
    res = run_capture(["docker", "image", "inspect", ref, "--format", "{{.Id}}"], check=False)
    return res.stdout.strip() if res.returncode == 0 else ""


def inspect_running_containers():
    """只读取 OIPivot 自身 Compose 项目中的运行容器，不触碰其他项目。"""
    has_tw = (TENANT_WEB_DIR / ".env.local").is_file() or (BASE_DIR / ".env.local").is_file()
    cmd, _ = base_compose_cmd(include_tenant_web=has_tw)
    lite = str(BASE_DIR / "compose.lite.yaml") in cmd
    res = run_capture([*cmd, "--profile", "extended", "ps", "-q"], cwd=BASE_DIR, check=False)
    if res.returncode != 0 or not res.stdout.strip():
        return {}
    ids = [line.strip() for line in res.stdout.splitlines() if line.strip()]
    ins = run_capture(["docker", "inspect", *ids], check=False)
    if ins.returncode != 0:
        return {}
    out = {}
    for item in json.loads(ins.stdout):
        labels = item.get("Config", {}).get("Labels") or {}
        svc = labels.get("com.docker.compose.service")
        if not svc or (lite and svc == "base-subscription"):
            continue
        mounts = {m.get("Destination"): m.get("Source") for m in (item.get("Mounts") or [])}
        out[svc] = {
            "id": item["Id"][:12],
            "image_ref": item.get("Config", {}).get("Image", ""),
            "image_id": item.get("Image", ""),
            "state": item.get("State", {}).get("Status", ""),
            "html_mount": mounts.get("/usr/share/nginx/html", ""),
            "domain_cert": labels.get("com.oipivot.domain-cert", ""),
        }
    return out


def other_compose_projects():
    res = run_capture(["docker", "compose", "ls", "--format", "json"], check=False)
    if res.returncode != 0 or not res.stdout.strip():
        return []
    projects = json.loads(res.stdout)
    return [p["Name"] for p in projects if not str(p.get("Name", "")).startswith("oipivot")]


def format_status_markdown(branch, head, dirty, rows):
    state = "含未提交修改" if dirty else "干净"
    lines = [
        f"基线：`{branch}@{head}`（工作区{state}）",
        "",
        "| 目标 | 容器状态 | 运行来源 | 镜像 / 挂载标识 |",
        "| --- | --- | --- | --- |",
    ]
    for r in rows:
        lines.append(f"| `{r['target']}` | {r['state']} | {r['source']} | `{r['detail']}` |")
    return "\n".join(lines)


def collect_status_rows(plan_data, containers):
    targets = []
    images = plan_data.get("images", [])
    if len(images) <= MAX_AUTO_IMAGES:
        for svc in images:
            targets.append(("service", svc))
            if svc == "base-iam":
                targets.append(("service", "platform-base-iam"))
    for proj in plan_data.get("projects", []):
        targets.append(("project", proj))
    for svc in sorted(containers):
        pair = ("project", "platform" if svc == "web" else svc) if svc in ("web", "tenant-web") else ("service", svc)
        if pair not in targets:
            targets.append(pair)
    rows = []
    for kind, name in targets:
        cname = "web" if (kind == "project" and name == "platform") else name
        info = containers.get(cname)
        if not info:
            rows.append({"target": name, "state": "未运行", "source": "未启动", "detail": "-"})
            continue
        if kind == "project":
            expected = str((ROOT / "frontend" / "project" / name / "dist").resolve())
            mounted = info["html_mount"]
            if mounted and Path(mounted).resolve() == Path(expected):
                source, detail = "本地构建挂载", mounted
            else:
                source, detail = "镜像内置静态文件", info["image_ref"]
        else:
            base_svc = "base-iam" if name == "platform-base-iam" else name
            local_tag = f"local/{base_svc}:dev"
            local_id = inspect_image_id(local_tag)
            if local_id and info["image_id"] == local_id:
                source = "本地构建镜像（最新）"
            elif info["image_ref"].startswith("local/"):
                source = "本地构建镜像（旧版）"
            else:
                source = "远端镜像"
            detail = f"{info['image_ref']} ({info['image_id'].removeprefix('sha256:')[:12]})"
        rows.append({"target": name, "state": info["state"], "source": source, "detail": detail})
    return rows


def cmd_status(args):
    branch, head, dirty = git_summary()
    p = plan_local(args.target)
    containers = inspect_running_containers()
    rows = collect_status_rows(p, containers)
    if args.markdown:
        print(format_status_markdown(branch, head, dirty, rows))
        return 0
    ctx = run_capture(["docker", "context", "show"], check=False).stdout.strip() or "unknown"
    others = other_compose_projects()
    print(f"分支: {branch}@{head} ({'有未提交修改' if dirty else '干净'}) | Docker context: {ctx}")
    if others:
        print(f"其他运行中的 Compose 项目（保持不动）: {', '.join(others)}")
    print(f"相对 {args.target} 受影响镜像: {p['images'] or '无'}；受影响宿主: {p['projects'] or '无'}")
    if not rows:
        print("当前无运行中的 OIPivot 容器，也无受影响的服务或宿主。")
        return 0
    print()
    print(format_status_markdown(branch, head, dirty, rows))
    return 0


def ensure_base_ready():
    if not (BASE_DIR / ".env.local").is_file():
        raise SystemExit("未找到 deploy/docker/base/.env.local。请先按 deploy/docker/base/README.md 运行 start.sh 初始化本机环境。")


def apply_service(svc, containers, dry_run):
    local_tag = f"local/{svc}:dev"
    targets = [svc]
    if svc == "base-iam" and "platform-base-iam" in containers:
        targets.insert(0, "platform-base-iam")
    build_cmd = ["make", "image", f"UNIT=service/{svc}", f"IMAGE={local_tag}"]
    cmd, _ = base_compose_cmd(include_tenant_web=False)
    if dry_run:
        print(f"[dry-run] DOCKER_DEFAULT_PLATFORM=linux/amd64 {' '.join(build_cmd)}")
        for cname in targets:
            print(f"[dry-run] {' '.join(cmd)} --profile extended -f - up -d --no-deps --no-build --pull never {cname}")
        return
    ensure_base_ready()
    missing = [c for c in targets if c not in containers]
    if missing:
        raise SystemExit(
            f"目标容器 {', '.join(missing)} 尚未运行。请先执行 deploy/docker/base/start.sh {svc} 拉起依赖（发现端口冲突时保留现场）。"
        )
    print(f"==> 构建本地镜像 {local_tag}", flush=True)
    subprocess.run(build_cmd, cwd=ROOT, env={**os.environ, "GOWORK": "off", "DOCKER_DEFAULT_PLATFORM": "linux/amd64"}, check=True)
    expected_id = inspect_image_id(local_tag)
    for cname in targets:
        override = service_override_yaml(cname, local_tag)
        subprocess.run(
            [*cmd, "--profile", "extended", "-f", "-", "up", "-d", "--no-deps", "--no-build", "--pull", "never", cname],
            cwd=BASE_DIR, input=override, text=True, check=True,
        )
    refreshed = inspect_running_containers()
    for cname in targets:
        actual_id = refreshed.get(cname, {}).get("image_id", "")
        if not expected_id or actual_id != expected_id:
            raise SystemExit(f"容器 {cname} 镜像校验失败：期望 {expected_id}，实际 {actual_id}")
        print(f"已更新 {cname} -> {local_tag} ({expected_id.removeprefix('sha256:')[:12]})")


def verify_host_index(url, dist_index, ca_cert):
    cmd = ["curl", "--noproxy", "*", "--retry", "5", "--retry-connrefused", "-fsS"]
    if ca_cert and Path(ca_cert).is_file():
        cmd.extend(["--cacert", str(ca_cert)])
    else:
        cmd.append("-k")
    cmd.append(url)
    served = run_capture(cmd).stdout
    expected = dist_index.read_text(encoding="utf-8")
    if served != expected:
        raise SystemExit(f"宿主首页校验不一致：{url} 返回内容与 {dist_index} 不同")


def apply_project(proj, containers, dry_run):
    proj_dir = ROOT / "frontend" / "project" / proj
    dist_dir = (proj_dir / "dist").resolve()
    build_cmd = ["pnpm", "--dir", f"frontend/project/{proj}", "build"]
    if proj == "member-web":
        if dry_run:
            print(f"[dry-run] {' '.join(build_cmd)}")
            return
        subprocess.run(build_cmd, cwd=ROOT, check=True)
        print(f"已构建 member-web 产物：{dist_dir}（成员站按租户域名网关挂载，见 frontend/project/member-web/README.md）")
        return
    cname = "web" if proj == "platform" else "tenant-web"
    include_tw = proj == "tenant-web"
    cmd, domain = base_compose_cmd(include_tenant_web=include_tw)
    if dry_run:
        print(f"[dry-run] {' '.join(build_cmd)}")
        print(f"[dry-run] {' '.join(cmd)} -f - up -d --no-deps --no-build --pull never {cname} (挂载 {dist_dir})")
        return
    ensure_base_ready()
    info = containers.get(cname)
    if not info:
        starter = "deploy/docker/base/start.sh" if proj == "platform" else "deploy/docker/tenant-web/start.sh"
        raise SystemExit(f"宿主容器 {cname} 未运行，请先执行 {starter}。")
    subprocess.run(build_cmd, cwd=ROOT, check=True)
    env = dict(os.environ)
    if include_tw and domain and info.get("domain_cert"):
        env["OIPIVOT_DOMAIN_CERT_ID"] = info["domain_cert"]
    override = host_override_yaml(cname, dist_dir)
    subprocess.run(
        [*cmd, "-f", "-", "up", "-d", "--no-deps", "--no-build", "--pull", "never", cname],
        cwd=TENANT_WEB_DIR if include_tw else BASE_DIR, env=env, input=override, text=True, check=True,
    )
    if include_tw and domain:
        url = f"https://{domain}/"
        ca = local_dir_path() / "domains" / domain / "tls" / "rootCA.pem"
    else:
        port_out = run_capture([*cmd, "port", cname, "443"], cwd=BASE_DIR).stdout.strip()
        port = port_out.rsplit(":", 1)[-1]
        url = f"https://localhost:{port}/"
        ca = local_dir_path() / "web-tls" / "rootCA.pem"
    verify_host_index(url, dist_dir / "index.html", ca)
    print(f"已挂载并核验 {proj} ({cname}) -> {url}")


def cmd_apply(args):
    p = plan_local(args.target)
    try:
        services, projects = select_apply_targets(p, args.services, args.projects, allow_all=args.all)
    except ValueError as err:
        raise SystemExit(str(err))
    if not services and not projects:
        print("没有检测到需要更新的本地服务镜像或前端宿主。")
        return 0
    containers = {} if args.dry_run else inspect_running_containers()
    for svc in services:
        apply_service(svc, containers, args.dry_run)
    for proj in projects:
        apply_project(proj, containers, args.dry_run)
    return 0


def cmd_restore(args):
    p = plan_local(args.target)
    services = parse_csv(args.services) if args.services else p.get("images", [])
    projects = parse_csv(args.projects) if args.projects else p.get("projects", [])
    if not args.services and len(services) > MAX_AUTO_IMAGES and not args.all:
        raise SystemExit("恢复范围超过 5 个服务，请用 SERVICES=... 指定或传 ALL=1。")
    containers = {} if args.dry_run else inspect_running_containers()
    base_cmd, _ = base_compose_cmd(include_tenant_web=False)
    for svc in services:
        targets = [svc]
        if svc == "base-iam" and ("platform-base-iam" in containers or args.dry_run):
            targets.insert(0, "platform-base-iam")
        for cname in targets:
            if args.dry_run:
                print(f"[dry-run] {' '.join(base_cmd)} --profile extended up -d --no-deps --no-build {cname}")
            elif cname in containers:
                subprocess.run([*base_cmd, "--profile", "extended", "up", "-d", "--no-deps", "--no-build", cname],
                               cwd=BASE_DIR, check=True)
                print(f"已恢复 {cname} 默认镜像配置")
    for proj in projects:
        if proj == "member-web":
            continue
        include_tw = proj == "tenant-web"
        cname = "web" if proj == "platform" else "tenant-web"
        cmd, domain = base_compose_cmd(include_tenant_web=include_tw)
        if args.dry_run:
            print(f"[dry-run] {' '.join(cmd)} up -d --no-deps --no-build {cname}")
            continue
        info = containers.get(cname)
        if not info:
            continue
        env = dict(os.environ)
        if include_tw and domain and info.get("domain_cert"):
            env["OIPIVOT_DOMAIN_CERT_ID"] = info["domain_cert"]
        subprocess.run([*cmd, "up", "-d", "--no-deps", "--no-build", cname],
                       cwd=TENANT_WEB_DIR if include_tw else BASE_DIR, env=env, check=True)
        print(f"已移除 {proj} ({cname}) 的本地静态目录挂载")
    return 0


def build_seed_sql(verifier):
    """生成平台库（mysql）与租户身份库（identity-mysql）的幂等种子语句，主键均 <= 15 字节。"""
    mysql_core = f"""
INSERT INTO user.auths (id,create_time,update_time,code,`join`,login)
VALUES ('tw-demo-auth',NOW(),NOW(),'default','{{}}','{{"enablePassword":true}}')
ON DUPLICATE KEY UPDATE login=JSON_SET(login,'$.enablePassword',CAST('true' AS JSON));
INSERT INTO user.users (id,create_time,update_time,name,password,`switch`)
VALUES ('lcl-usr-east',NOW(),NOW(),'local-east-admin','{verifier}',1),
       ('tw-demo-user',NOW(),NOW(),'workspace-demo','{verifier}',1),
       ('lcl-usr-west',NOW(),NOW(),'local-west-admin','{verifier}',1)
ON DUPLICATE KEY UPDATE password=VALUES(password),`switch`=1;
INSERT INTO tenant.tenants (id,create_time,update_time,name,realm,kind,`switch`)
VALUES ('tw-local-east',NOW(),NOW(),'演示单位 · 华东','default','organization',1),
       ('tw-local-west',NOW(),NOW(),'演示单位 · 西部','default','organization',1)
ON DUPLICATE KEY UPDATE `switch`=1;
""".strip()

    platform_iam = f"""
INSERT INTO iam.staffs (id,name,tenant_id,password,`switch`,create_time,update_time)
VALUES ('lcl-plat-admin','local-platform-admin','1000','{verifier}',1,NOW(),NOW()),
       ('lcl-plat-deny','local-platform-viewer','1000','{verifier}',1,NOW(),NOW())
ON DUPLICATE KEY UPDATE password=VALUES(password),`switch`=1;
INSERT IGNORE INTO iam.casbin_rules (ptype,v0,v1,v2,v3)
VALUES ('g','t:1000','r:admin','0',''),
       ('g','u:lcl-plat-admin','r:admin','0','');
""".strip()

    tenant_iam = """
INSERT INTO iam.staffs (id,create_time,update_time,name,user_id,tenant_id,is_bind,`switch`)
VALUES ('tw-admin-east',NOW(),NOW(),'华东管理员','lcl-usr-east','tw-local-east',1,1),
       ('tw-demo-east',NOW(),NOW(),'华东普通员工','tw-demo-user','tw-local-east',1,1),
       ('tw-admin-west',NOW(),NOW(),'西部管理员','lcl-usr-west','tw-local-west',1,1)
ON DUPLICATE KEY UPDATE user_id=VALUES(user_id),is_bind=1,`switch`=1;
INSERT IGNORE INTO iam.casbin_rules (ptype,v0,v1,v2,v3)
VALUES ('g','t:tw-local-east','r:admin','0',''),
       ('g','u:tw-admin-east','r:admin','0',''),
       ('g','t:tw-local-west','r:admin','0',''),
       ('g','u:tw-admin-west','r:admin','0','');
""".strip()

    member_sql = f"""
INSERT INTO shared_member.auths (id,tenant_id,remark,create_time,update_time,code,register,login)
VALUES ('lcl-auth-east','tw-local-east','',NOW(),NOW(),'default','{{}}','{{"allowPassword":true}}'),
       ('lcl-auth-west','tw-local-west','',NOW(),NOW(),'default','{{}}','{{"allowPassword":true}}')
ON DUPLICATE KEY UPDATE login=JSON_SET(login,'$.allowPassword',CAST('true' AS JSON));
INSERT INTO shared_member.members (id,tenant_id,`switch`,password,create_time,update_time,name,verified)
VALUES ('lcl-mbr-east','tw-local-east',1,'{verifier}',NOW(),NOW(),'member-east',1),
       ('lcl-mbr-west','tw-local-west',1,'{verifier}',NOW(),NOW(),'member-west',1)
ON DUPLICATE KEY UPDATE password=VALUES(password),`switch`=1,verified=1;
INSERT INTO shared_member.identities (id,tenant_id,`switch`,create_time,update_time,code,nickname,bio,source,member_id)
VALUES ('lcl-id-east0','tw-local-east',1,NOW(),NOW(),'default','华东成员','','system','lcl-mbr-east'),
       ('lcl-id-west0','tw-local-west',1,NOW(),NOW(),'default','西部成员','','system','lcl-mbr-west'),
       ('lcl-id-east1','tw-local-east',1,NOW(),NOW(),'student','华东学员','','system','lcl-mbr-east'),
       ('lcl-id-east2','tw-local-east',1,NOW(),NOW(),'creator','华东创作者','','system','lcl-mbr-east'),
       ('lcl-id-west1','tw-local-west',1,NOW(),NOW(),'student','西部学员','','system','lcl-mbr-west')
ON DUPLICATE KEY UPDATE `switch`=1,nickname=VALUES(nickname);
""".strip()
    return {"mysql_core": mysql_core, "platform_iam": platform_iam, "tenant_iam": tenant_iam, "member": member_sql}


def build_clean_sql():
    """仅按主键清理 local-seed 写入的 lcl-* 与 tw-admin-* 验收账号，保留 demo.py 与用户原有数据。"""
    return {
        "member": (
            "DELETE FROM shared_member.identities WHERE id IN ('lcl-id-east0','lcl-id-west0','lcl-id-east1','lcl-id-east2','lcl-id-west1');\n"
            "DELETE FROM shared_member.members WHERE id IN ('lcl-mbr-east','lcl-mbr-west');\n"
            "DELETE FROM shared_member.auths WHERE id IN ('lcl-auth-east','lcl-auth-west');"
        ),
        "platform_iam": (
            "DELETE FROM iam.casbin_rules WHERE ptype='g' AND v0 IN ('u:lcl-plat-admin','u:lcl-plat-deny');\n"
            "DELETE FROM iam.staffs WHERE id IN ('lcl-plat-admin','lcl-plat-deny');"
        ),
        "tenant_iam": (
            "DELETE FROM iam.casbin_rules WHERE ptype='g' AND v0 IN ('u:tw-admin-east','u:tw-admin-west');\n"
            "DELETE FROM iam.staffs WHERE id IN ('tw-admin-east','tw-admin-west');"
        ),
        "mysql_core": "DELETE FROM user.users WHERE id IN ('lcl-usr-east','lcl-usr-west');",
    }


def exec_mysql(cmd, db_service, statement):
    subprocess.run(
        [*cmd, "exec", "-T", db_service, "sh", "-c",
         'MYSQL_PWD="$(cat /run/db-root)" exec mysql --default-character-set=utf8mb4 -uroot'],
        cwd=BASE_DIR, input=f"START TRANSACTION;\n{statement}\nCOMMIT;\n", text=True, check=True,
    )


def table_exists(cmd, db_service, schema_name, table_name):
    query = (
        "SELECT COUNT(*) FROM information_schema.tables "
        f"WHERE table_schema='{schema_name}' AND table_name='{table_name}';"
    )
    res = subprocess.run(
        [*cmd, "exec", "-T", db_service, "sh", "-c",
         'MYSQL_PWD="$(cat /run/db-root)" exec mysql -N -B -uroot'],
        cwd=BASE_DIR, input=query, text=True, capture_output=True, check=False,
    )
    return res.returncode == 0 and res.stdout.strip() == "1"


def load_or_create_seed_password(account_file):
    if account_file.is_file():
        try:
            saved = json.loads(account_file.read_text(encoding="utf-8"))
            if saved.get("password"):
                return saved["password"]
        except json.JSONDecodeError:
            pass
    return secrets.token_urlsafe(24)


def write_account_file(account_file, password, member_seeded):
    account_file.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    payload = {
        "password": password,
        "memberSeeded": member_seeded,
        "accounts": [
            {k: v for k, v in item.items() if k != "db"}
            for item in SEED_ACCOUNTS
            if member_seeded or item["db"] != "member"
        ],
    }
    fd = os.open(account_file, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(payload, handle, ensure_ascii=False, indent=2)


def print_seed_summary(account_file, member_seeded):
    print(f"验收账号凭据文件（0600，已忽略提交）：{account_file}")
    print("| 身份 | 租户 | 登录名 | 用途 | 状态 |")
    print("| --- | --- | --- | --- | --- |")
    for item in SEED_ACCOUNTS:
        ready = "已就绪" if (member_seeded or item["db"] != "member") else "跳过（shared-member 未建表）"
        print(f"| {item['identity']} | `{item['tenant_id']}` | `{item['login']}` | {item['purpose']} | {ready} |")


def cmd_seed(args):
    account_file = local_dir_path() / "acceptance-accounts.json"
    if args.dry_run:
        mode = "清理 lcl-* / tw-admin-* 验收种子" if args.clean else "幂等写入平台员工、双租户员工与成员验收种子"
        print(f"[dry-run] {mode}；凭据文件位置：{account_file}")
        print_seed_summary(account_file, member_seeded=True)
        return 0
    ensure_base_ready()
    containers = inspect_running_containers()
    for required in ("mysql", "identity-mysql"):
        if required not in containers:
            raise SystemExit(f"数据库容器 {required} 未运行，请先启动本机工作台（deploy/docker/base/start.sh）。")
    cmd, _ = base_compose_cmd(include_tenant_web=False)
    has_platform_iam = table_exists(cmd, "mysql", "iam", "staffs")
    has_tenant_iam = table_exists(cmd, "identity-mysql", "iam", "staffs")
    has_user_tenant = table_exists(cmd, "mysql", "user", "users") and table_exists(cmd, "mysql", "tenant", "tenants")
    has_member = table_exists(cmd, "mysql", "shared_member", "members")
    if args.clean:
        clean = build_clean_sql()
        if has_member:
            exec_mysql(cmd, "mysql", clean["member"])
        if has_platform_iam:
            exec_mysql(cmd, "mysql", clean["platform_iam"])
        if has_tenant_iam:
            exec_mysql(cmd, "identity-mysql", clean["tenant_iam"])
        if has_user_tenant:
            exec_mysql(cmd, "mysql", clean["mysql_core"])
        if account_file.is_file():
            account_file.unlink()
        print("已按主键回收 local-seed 创建的验收账号。")
        return 0
    if not (has_user_tenant and has_tenant_iam):
        raise SystemExit("user / tenant / 租户 iam 尚未完成建表，请先启动 base-user、base-tenant 和 base-iam。")
    password = load_or_create_seed_password(account_file)
    sql = build_seed_sql(pbkdf2_verifier(password))
    exec_mysql(cmd, "mysql", sql["mysql_core"])
    if has_platform_iam:
        exec_mysql(cmd, "mysql", sql["platform_iam"])
    exec_mysql(cmd, "identity-mysql", sql["tenant_iam"])
    if has_member:
        exec_mysql(cmd, "mysql", sql["member"])
    if "base-iam" in containers and (TENANT_WEB_DIR / "seed-menus.sh").is_file():
        subprocess.run(["./seed-menus.sh"], cwd=TENANT_WEB_DIR, check=False)
    if "platform-base-iam" in containers and has_platform_iam:
        subprocess.run([*cmd, "restart", "--no-deps", "platform-base-iam"], cwd=BASE_DIR, check=False)
    if "base-iam" in containers:
        subprocess.run([*cmd, "restart", "--no-deps", "base-iam"], cwd=BASE_DIR, check=False)
    write_account_file(account_file, password, member_seeded=has_member)
    print_seed_summary(account_file, member_seeded=has_member)
    return 0


def build_parser():
    parser = argparse.ArgumentParser(description="OIPivot 本地环境更新与验收种子辅助")
    sub = parser.add_subparsers(dest="command", required=True)

    st = sub.add_parser("status", help="查看当前工作区影响面与本地容器运行版本")
    st.add_argument("--target", default="origin/dev")
    st.add_argument("--markdown", action="store_true", help="输出可直接贴入 PR 验收记录的 Markdown 表格")

    ap = sub.add_parser("apply", help="构建受影响服务的本地镜像并挂载受影响前端宿主")
    ap.add_argument("--target", default="origin/dev")
    ap.add_argument("--services", default="")
    ap.add_argument("--projects", default="")
    ap.add_argument("--all", action="store_true")
    ap.add_argument("--dry-run", action="store_true")

    rs = sub.add_parser("restore", help="移除本地镜像与静态目录覆盖，恢复 Compose 默认配置")
    rs.add_argument("--target", default="origin/dev")
    rs.add_argument("--services", default="")
    rs.add_argument("--projects", default="")
    rs.add_argument("--all", action="store_true")
    rs.add_argument("--dry-run", action="store_true")

    sd = sub.add_parser("seed", help="幂等准备或回收四类身份的本地验收账号")
    sd.add_argument("--clean", action="store_true")
    sd.add_argument("--dry-run", action="store_true")
    return parser


def main(argv=None):
    args = build_parser().parse_args(argv)
    dispatch = {"status": cmd_status, "apply": cmd_apply, "restore": cmd_restore, "seed": cmd_seed}
    return dispatch[args.command](args)


if __name__ == "__main__":
    sys.exit(main())
