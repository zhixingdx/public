#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
[[ -e .env.local ]] || cp .env.example .env.local
[[ -e ../base/.env.local ]] || { echo "请先运行 base/start.sh" >&2; exit 1; }
python3 ../base/init-local.py
compose=(docker compose --env-file ../base/.env.local --env-file .env.local -f ../base/compose.yaml -f compose.yaml)
"${compose[@]}" up -d --no-build tenant-web
