#!/usr/bin/env bash
# 本地 Compose 和隔离镜像验收共用。控制面还会校验 test 环境、单机拓扑和操作摘要。
set -euo pipefail
cd "$(dirname "$0")"
prepare=018f47a2-9735-7c1d-8f28-f19667ea9a01
activate=018f47a2-9735-7c1d-8f28-f19667ea9a02
control=("$@" -conf /etc/oipivot/stat -allow-test-standalone-unsafe)
step() {
  "${control[@]}" -action status | python3 -c 'import json, sys
from state import local_watch_step
print(local_watch_step(json.load(sys.stdin), *sys.argv[1:]))' "$prepare" "$activate"
}
next=$(step)
if [[ $next == ready ]]; then exit 0; fi
flags=(-allow-write -operator local -ticket LOCAL-WATCH -reason bootstrap -route-version v1 -expected-epoch 0)
if [[ $next == prepare ]]; then
  "${control[@]}" -action prepare-registry -bootstrap-if-absent "${flags[@]}" -operation-id "$prepare" >/dev/null
fi
"${control[@]}" -action activate "${flags[@]}" -operation-id "$activate" >/dev/null
[[ $(step) == ready ]] || { echo "参与度路由尚未完全激活" >&2; exit 1; }
