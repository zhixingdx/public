#!/usr/bin/env bash
# 无参数启动工作台，指定 base-* 或 shared-* 只启动所选服务及其依赖。
set -euo pipefail
cd "$(dirname "$0")"
[[ -e .env.local ]] || cp .env.example .env.local
compose=(docker compose --env-file .env.local -f compose.yaml)
source ./domain.sh
configure_tenant_validity .
if [[ ${1:-} == --paas-trial ]]; then
  shift
  export COMPOSE_PROJECT_NAME=oipivot-paas-trial
  export OIPIVOT_LOCAL_DIR="$PWD/.local-paas-trial"
  export PLATFORM_PORT=${PAAS_TRIAL_PORT:-18002}
  export PLATFORM_STORAGE_ORIGIN="https://localhost:$PLATFORM_PORT"
  compose+=(-p oipivot-paas-trial -f paas-trial.yaml)
  unset OIPIVOT_LOCAL_DOMAIN
else
  enable_local_domain .
fi
if [[ ${1:-} == all && $# == 1 ]]; then
  shift
  compose+=(--profile extended)
fi
services_known=$("${compose[@]}" --profile extended config --no-env-resolution --services)
for service in "$@"; do
  [[ $service == platform-base-iam ]] && continue
  if [[ $service =~ ^(base|shared)-[a-z][a-z0-9-]*$ ]] && grep -Fxq "$service" <<< "$services_known"; then continue; fi
  echo "用法：$0 [--paas-trial] [all | base-服务 ... | shared-服务 ... | platform-base-iam]" >&2
  exit 2
done
# 审计 Portal 要校验期限，订阅服务又依赖审计写入。单独启动审计时并列启动核验端，避免循环等待。
if [[ $TENANT_VALIDITY_MODE != disabled && " $* " != *" base-subscription "* && " $* " == *" base-audit "* ]]; then
  set -- "$@" base-subscription
fi
if [[ -n ${OIPIVOT_LOCAL_DIR:-} && $OIPIVOT_LOCAL_DIR != /* ]]; then export OIPIVOT_LOCAL_DIR="$PWD/$OIPIVOT_LOCAL_DIR"; fi
local_dir=$(python3 init-local.py --print-dir)
workbench=false
if [[ $# == 0 ]]; then
  workbench=true
  if grep -Eq "^[[:space:]]*adminPhone: ''$" "$local_dir/iam/login.local.yaml"; then
    echo "请先填写 $local_dir/iam/login.local.yaml 的管理员手机号。仅用口令登录可删除 third_oauth。" >&2
    exit 1
  fi
fi
# Compose 提供所选服务的传递依赖，用于只初始化本次需要的数据库。
selection=("${compose[@]}")
if [[ $# -gt 0 ]]; then selection+=(--profile extended); fi
services=$("${selection[@]}" config --format json "$@" | python3 -c 'import json, sys; print(*json.load(sys.stdin)["services"], sep="\n")')
mysql_root() {
  "${compose[@]}" exec -T mysql sh -c 'MYSQL_PWD="$(cat /run/db-root)" exec mysql -uroot "$@"' sh "$@"
}
"${compose[@]}" up --wait -d mysql
if grep -Eq '^(temporal|hydra|base-artifact|base-static)$' <<<"$services"; then
  mysql_root < "$local_dir/management/setup.sql"
fi
if grep -qx base-dataset <<<"$services"; then mysql_root < "$local_dir/dataset/setup.sql"; fi
for name in $services; do
  folder="$local_dir/extended/${name#base-}"
  [[ -f "$folder/setup.sql" ]] || continue
  mysql_root < "$folder/setup.sql"
done
# 仅引导新建的本机参与度库，不自动恢复已被人工排空的路由。
if grep -qx base-stat <<<"$services" && python3 - "$local_dir/extended/stat/config.yaml" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1]))
policy = cfg.get("extra", {}).get("engagement", {})
sys.exit(0 if cfg.get("server", {}).get("env") == "test" and policy.get("enabled") and
         policy["durability"]["mysqlDurabilityProvider"] == "TEST_STANDALONE_UNSAFE" else 1)
PY
then
  "${selection[@]}" up -d --wait engagement-redis
  bash activate-watch.sh "${selection[@]}" run --rm -T --no-deps --entrypoint /engagement-control base-stat
fi
"${selection[@]}" up -d --no-build "$@"
# 镜像公开的最低 TCP 端口是服务主入口，在项目网络内等待其就绪。
endpoints=()
for service in $services; do
  case "$service" in base-*|shared-*|platform-base-iam) ;; *) continue ;; esac
  id=$("${selection[@]}" ps -q "$service")
  port=$(docker inspect "$id" --format '{{json .Config.ExposedPorts}}' | python3 -c 'import json,sys; print(min(int(k.split("/")[0]) for k in json.load(sys.stdin) if k.endswith("/tcp")))')
  endpoints+=("$service:${port:?缺少服务监听端口}")
done
"${compose[@]}" exec -T redis bash -ec '
  deadline=$(($(date +%s) + 120))
  for endpoint do
    until timeout 2 bash -c "exec 3<>/dev/tcp/\$1/\$2" _ "${endpoint%:*}" "${endpoint##*:}" 2>/dev/null; do
      if [ "$(date +%s)" -ge "$deadline" ]; then echo "$endpoint 未就绪，请检查该服务的日志" >&2; exit 1; fi
      sleep 1
    done
  done' sh "${endpoints[@]}"
if ! $workbench; then exit 0; fi
port=$("${compose[@]}" port web 443)
trust="$local_dir/web-tls/rootCA.pem"
[[ -f $trust ]] || trust="$(mkcert -CAROOT)/rootCA.pem"
for ((i=0; i<120; i++)); do
  if curl --noproxy '*' --cacert "$trust" --max-time 2 -fsS "https://$port/api/platform/base/iam/portal/oauth/third/providers" >/dev/null 2>&1; then
    echo "工作台已就绪 https://$port/staff/login"
    exit 0
  fi
  sleep 1
done
echo 'IAM 登录入口未就绪，请查看 Compose 服务日志。' >&2
exit 1
