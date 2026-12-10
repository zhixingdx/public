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
