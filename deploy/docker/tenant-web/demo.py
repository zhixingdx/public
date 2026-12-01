"""为本地员工工作台创建两个演示单位和对应的普通员工。"""
import base64
import hashlib
import os
from pathlib import Path
import secrets
import subprocess

here = Path(__file__).resolve().parent
local = here / ".local"
local.mkdir(mode=0o700, exist_ok=True)
password_file = local / "demo-password"
if not password_file.exists():
    with os.fdopen(os.open(password_file, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as file:
        file.write(secrets.token_urlsafe(24))
password = password_file.read_text().strip()
salt = secrets.token_bytes(16)
digest = hashlib.pbkdf2_hmac("sha256", password.encode(), salt, 600000)
encoded = [base64.b64encode(value).decode().rstrip("=") for value in (salt, digest)]
verifier = "$".join(["pbkdf2-sha256", "600000", *encoded])

def seed(service, sql):
    subprocess.run([
        "docker", "compose", "--env-file", "../base/.env.local", "-f", "../base/compose.yaml",
        "exec", "-T", service, "sh", "-c",
        'MYSQL_PWD="$(cat /run/db-root)" exec mysql --default-character-set=utf8mb4 -uroot',
    ], cwd=here, input="START TRANSACTION;\n" + sql + "\nCOMMIT;", text=True, check=True)

# 只打开本地目录的密码登录位。重复执行不会重设演示口令或员工授权。
seed("mysql", f"""
INSERT INTO user.auths (id,create_time,update_time,tenant_id,`join`,login)
VALUES ('tw-demo-auth',NOW(),NOW(),'1000','{{}}','{{"enablePassword":true}}')
ON DUPLICATE KEY UPDATE login=JSON_SET(login,'$.enablePassword',CAST('true' AS JSON));
INSERT INTO user.users (id,create_time,update_time,tenant_id,name,password,`switch`)
VALUES ('tw-demo-user',NOW(),NOW(),'1000','workspace-demo','{verifier}',1),
       ('tw-demo-solo',NOW(),NOW(),'1000','workspace-solo','{verifier}',1)
ON DUPLICATE KEY UPDATE id=id;
INSERT INTO tenant.tenants (id,create_time,update_time,name,realm,kind,`switch`)
VALUES ('tw-local-east',NOW(),NOW(),'演示单位 · 华东','default','organization',1),
       ('tw-local-west',NOW(),NOW(),'演示单位 · 西部','default','organization',1)
ON DUPLICATE KEY UPDATE id=id;
""")
seed("identity-mysql", """
INSERT INTO iam.staffs (id,create_time,update_time,name,user_id,tenant_id,is_bind,`switch`)
VALUES ('tw-demo-east',NOW(),NOW(),'华东员工','tw-demo-user','tw-local-east',1,1),
       ('tw-demo-west',NOW(),NOW(),'西部员工','tw-demo-user','tw-local-west',1,1),
       ('tw-solo-staff',NOW(),NOW(),'单单位员工','tw-demo-solo','tw-local-east',1,1)
ON DUPLICATE KEY UPDATE id=id;
""")
print("本地演示用户 workspace-demo 已就绪，口令保存在 deploy/docker/tenant-web/.local/demo-password。")
