#!/usr/bin/env bash
# 只操作当前本地 Compose 项目的普通租户 IAM，保留平台 IAM 与行业项目授权。
set -euo pipefail
cd "$(dirname "$0")"
case ${1:-web} in
  web) catalog=menus.sql ;;
  workspace-app) catalog=../tenant-app/menus.sql ;;
  *) echo "未知租户菜单类型" >&2; exit 2 ;;
esac
compose=(docker compose --env-file ../base/.env.local --env-file .env.local -f ../base/compose.yaml -f compose.yaml --profile extended)
source ../base/domain.sh
configure_tenant_validity ../base
services=$("${compose[@]}" ps --orphans=false --status running --services | paste -sd, -)
[[ $services =~ ^[a-zA-Z0-9_,.-]+$ && ,$services, == *,base-iam,* ]] || {
  echo "租户 IAM 未运行，请先启动 tenant-web" >&2
  exit 1
}

# 等待 IAM 完成建表及 Casbin 加载，重启后也等到租户接口就绪。
wait_for_iam() {
  "${compose[@]}" exec -T identity-redis bash -ec '
    for ((n=0; n<120; n++)); do
      if timeout 2 bash -c "exec 3<>/dev/tcp/base-iam/12006" 2>/dev/null; then exit 0; fi
      sleep 1
    done
    echo "租户 IAM 未就绪" >&2; exit 1'
}
wait_for_iam
result=$({
  printf "SET @services='%s';\n" "$services"
  cat "$catalog"
} | "${compose[@]}" exec -T identity-mysql sh -ec 'MYSQL_PWD="$(cat /run/db-root)" exec mysql -N -B --default-character-set=utf8mb4 -uroot iam')
[[ $result =~ ^[0-9]+$ ]] || { echo "租户菜单初始化失败，$result" >&2; exit 1; }
if [[ $result != 0 ]]; then
  "${compose[@]}" exec -T identity-redis redis-cli DEL tenant-iam:policies:all tenant-iam:operation:all >/dev/null
  "${compose[@]}" restart --no-deps base-iam
  wait_for_iam
fi
echo "租户菜单初始化完成，新增或更新 $result 条策略、操作和关联记录"
