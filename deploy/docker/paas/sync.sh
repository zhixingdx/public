#!/usr/bin/env bash
# 由值班人员用已登录的 crane 将审核过的 linux/amd64 清单同步至广州。
set -euo pipefail
cd "$(dirname "$0")"
anonymous=$(mktemp -d)
trap 'rm -rf "$anonymous"' EXIT
status=0
while read -r source target digest; do
  [[ $(crane digest --platform linux/amd64 "$source") == "$digest" ]]
  if ! current=$(crane digest "$target" 2>"$anonymous/lookup-error"); then
    case "$(tail -n 1 "$anonymous/lookup-error")" in
      *": MANIFEST_UNKNOWN:"*|*": NAME_UNKNOWN:"*) current="" ;;
      *) echo "$target 查询失败，未推送。" >&2
         cat "$anonymous/lookup-error" >&2
         status=1
         continue ;;
    esac
  fi
  if [[ -n ${1:-} && -n "$current" && "$current" != "$digest" ]]; then
    echo "$target 的已有摘要与锁定版本不同，请核对。" >&2
    status=1
    continue
  fi
  if [[ "$current" != "$digest" ]]; then
    crane copy "${source%:*}@$digest" "$target"
  fi
  if [[ $(DOCKER_CONFIG="$anonymous" crane digest "$target") != "$digest" ]]; then
    echo "$target 匿名回读失败，请检查可见性和摘要。" >&2
    status=1
    continue
  fi
  echo "$target $digest"
done < "${1:-images.lock}"
exit "$status"
