#!/usr/bin/env bash
# 无参数仅快速拉起租户宿主；传入 --extended、all 或扩展服务名时一并初始化扩展库并启动所需后端。
set -euo pipefail
cd "$(dirname "$0")"
[[ -e .env.local ]] || cp .env.example .env.local
[[ -e ../base/.env.local ]] || { echo "请先运行 base/start.sh" >&2; exit 1; }
compose=(docker compose --env-file ../base/.env.local --env-file .env.local -f ../base/compose.yaml -f compose.yaml)
source ../base/domain.sh
enable_local_domain ../base .
prepare_local() {
  local_dir=$(python3 ../base/init-local.py --print-dir)
  if [[ -n $OIPIVOT_LOCAL_DOMAIN ]]; then
    OIPIVOT_DOMAIN_CERT_ID=$(openssl x509 -in "$local_dir/domains/$OIPIVOT_LOCAL_DOMAIN/tls/cert.pem" -noout -fingerprint -sha256)
    export OIPIVOT_DOMAIN_CERT_ID
  fi
}
if [[ $# -eq 0 ]]; then
  prepare_local
  "${compose[@]}" up -d --no-build tenant-web
  exec ./seed-menus.sh
fi

if [[ $# -eq 1 && ( $1 == --extended || $1 == all ) ]]; then
  shift
else
  services_known=$(docker compose --env-file ../base/.env.example -f ../base/compose.yaml --profile extended config --no-env-resolution --services)
  for service in "$@"; do
    if [[ $service == platform-base-iam ]] || { [[ $service =~ ^(base|shared)-[a-z][a-z0-9-]*$ ]] && grep -Fxq "$service" <<< "$services_known"; }; then
      continue
    fi
    echo "用法：$0 [--extended | all | base-服务 ... | shared-服务 ... | platform-base-iam]" >&2
    exit 2
  done
  set -- "$@" tenant-web
fi

prepare_local
selection=("${compose[@]}" --profile extended)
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
"${selection[@]}" up -d --no-build "$@"
exec ./seed-menus.sh
