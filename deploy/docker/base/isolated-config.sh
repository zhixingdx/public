#!/usr/bin/env bash
# 独立验收在写临时配置时统一加入精简部署的默认值，兼容文件和目录只读挂载。
# 订阅专项及完整业务环境直接使用各自配置，不经过此入口。
set -euo pipefail
cat "$(dirname "$0")/tenant-validity/disabled.yaml" -
