# 启动脚本共用 Compose 解析出的模式，保证命令行环境和 .env.local 的优先级一致。
configure_tenant_validity() {
  local base_dir=$1 mode settings purchase
  settings=$("${compose[@]}" config --no-env-resolution --environment)
  mode=$(sed -n 's/^TENANT_VALIDITY_MODE=//p' <<< "$settings")
  purchase=$(sed -n 's/^OIPIVOT_SUBSCRIPTION_PURCHASE=//p' <<< "$settings")
  export TENANT_VALIDITY_MODE=${mode:-local}
  export OIPIVOT_SUBSCRIPTION_PURCHASE=${purchase:-false}
  case "$OIPIVOT_SUBSCRIPTION_PURCHASE" in
    true)
      if [[ $TENANT_VALIDITY_MODE == disabled ]]; then
        echo '精简部署不包含订阅服务，不能启用套餐购买' >&2
        return 2
      fi
      compose+=(-f "$base_dir/compose.trade.yaml")
      ;;
    false) ;;
    *) echo 'OIPIVOT_SUBSCRIPTION_PURCHASE 仅支持 true 或 false' >&2; return 2 ;;
  esac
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
