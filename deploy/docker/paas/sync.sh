#!/usr/bin/env bash
# 由值班人员用已登录的 crane 将审核过的 linux/amd64 清单同步至广州。
set -euo pipefail
cd "$(dirname "$0")"
anonymous=$(mktemp -d)
trap 'rm -rf "$anonymous"' EXIT
while read -r source target digest; do
  [[ $(crane digest --platform linux/amd64 "$source") == "$digest" ]]
  if [[ $(crane digest "$target" 2>/dev/null || true) != "$digest" ]]; then
    crane copy "${source%:*}@$digest" "$target"
  fi
  [[ $(DOCKER_CONFIG="$anonymous" crane digest "$target") == "$digest" ]]
  echo "$target $digest"
done < images.lock
