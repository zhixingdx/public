# 启动脚本共用 Compose 解析出的模式，保证命令行环境和 .env.local 的优先级一致。
configure_tenant_validity() {
  local base_dir=$1 mode
  mode=$("${compose[@]}" config --no-env-resolution --environment | sed -n 's/^TENANT_VALIDITY_MODE=//p')
  export TENANT_VALIDITY_MODE=${mode:-local}
  case "$TENANT_VALIDITY_MODE" in
    local) ;;
    disabled) compose+=(-f "$base_dir/compose.lite.yaml") ;;
    header) compose+=(-f "$base_dir/compose.tenant-validity.jwt.yaml") ;;
    *) echo 'TENANT_VALIDITY_MODE 仅支持 local、header 或 disabled' >&2; return 2 ;;
  esac
}

# 从 Compose 的有效环境读取本机域名，保留 shell 与 .env.local 的优先级。
enable_local_domain() {
  local base_dir=$1
  OIPIVOT_LOCAL_DOMAIN=$("${compose[@]}" config --no-env-resolution --environment | sed -n 's/^OIPIVOT_LOCAL_DOMAIN=//p')
  export OIPIVOT_LOCAL_DOMAIN
  if [[ -n $OIPIVOT_LOCAL_DOMAIN ]]; then
    compose+=(-f "$base_dir/compose.domain.yaml")
    if [[ $# -gt 1 ]]; then compose+=(-f "$2/compose.domain.yaml"); fi
  fi
}
