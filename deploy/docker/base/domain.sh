verify_account_reader() {
  local name=$1 profile=$2 accounts=$3
  case "$profile" in
    "") ;;
    extended)
      if [[ $TENANT_VALIDITY_MODE == disabled ]]; then
        echo '精简部署不含租期核验，不能启用业务' >&2
        return 2
      fi
      if [[ ! $accounts =~ ^([A-Za-z0-9._-]+|\[[0-9a-fA-F:]+\]):([0-9]{1,5})$ ]] ||
         (( 10#${BASH_REMATCH[2]} == 0 || 10#${BASH_REMATCH[2]} > 65535 )); then
        echo "启用业务须配置 OIPIVOT_${name}_ACCOUNTS_ADDR，填写本项目账号归档 mTLS 入口的主机和端口" >&2
        return 2
      fi
      ;;
    *) echo "OIPIVOT_${name}_PROFILE 仅支持留空或 extended" >&2; return 2 ;;
  esac
}

# 启动脚本共用 Compose 解析出的模式，保证命令行环境和 .env.local 的优先级一致。
configure_tenant_validity() {
  local base_dir=$1 mode settings purchase pickup name profile accounts
  settings=$("${compose[@]}" config --no-env-resolution --environment)
  mode=$(sed -n 's/^TENANT_VALIDITY_MODE=//p' <<< "$settings")
  purchase=$(sed -n 's/^OIPIVOT_SUBSCRIPTION_PURCHASE=//p' <<< "$settings")
  pickup=$(sed -n 's/^OIPIVOT_PICKUP_FULFILLMENT=//p' <<< "$settings")
  export TENANT_VALIDITY_MODE=${mode:-local}
  for name in CART PROMOTION; do
    profile=$(sed -n "s/^OIPIVOT_${name}_PROFILE=//p" <<< "$settings")
    accounts=$(sed -n "s/^OIPIVOT_${name}_ACCOUNTS_ADDR=//p" <<< "$settings")
    verify_account_reader "$name" "$profile" "$accounts" || return 2
    case "$name:$profile" in
      CART:extended) compose+=(-f "$base_dir/compose.cart.yaml") ;;
      PROMOTION:extended) compose+=(-f "$base_dir/compose.promotion.yaml") ;;
    esac
    export "OIPIVOT_${name}_PROFILE=$profile" "OIPIVOT_${name}_ACCOUNTS_ADDR=$accounts"
  done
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
  case "${pickup:-false}" in
    true) compose+=(-f "$base_dir/compose.pickup.yaml") ;;
    false) ;;
    *) echo 'OIPIVOT_PICKUP_FULFILLMENT 仅支持 true 或 false' >&2; return 2 ;;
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
