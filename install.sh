#!/bin/sh
# 用法为 sh install.sh [v0.3.0]，不传版本时解析公开仓最新稳定版。
set -eu
export LC_ALL=C
umask 077
base=https://github.com/zhixingdx/public/releases

fail() { printf '%s\n' "$1" >&2; exit 1; }

# 禁用本机 curl 配置，只跟随一次已核准的 GitHub 附件跳转。
request() {
  curl -q --fail --silent --show-error --proto '=https' --retry 2 --connect-timeout 15 --max-time 300 \
    --output "$2" --write-out '%{http_code} %{redirect_url}' "$1"
}
download() {
  reply=$(request "$base/download/$version/$1" "$work/$1")
  case "$reply" in
    "200 ") return ;;
    "302 https://release-assets.githubusercontent.com/"*|"302 https://objects.githubusercontent.com/"*)
      reply=$(request "${reply#302 }" "$work/$1")
      [ "$reply" = "200 " ] || fail "附件跳转异常" ;;
    *) fail "附件下载地址异常" ;;
  esac
}

[ "$#" -le 1 ] || fail "用法为 sh install.sh [v0.3.0]"
version=${1-latest}
if [ "$version" = latest ]; then
  reply=$(request "$base/latest" /dev/null)
  case "$reply" in "302 $base/tag/"*) version=${reply##*/} ;; *) fail "无法确定最新稳定版" ;; esac
  [ "$reply" = "302 $base/tag/$version" ] && [ "${version#*-}" = "$version" ] || fail "最新版本不是稳定版"
fi
case "$version" in ''|*[!a-z0-9.-]*) fail "版本格式不合法" ;; esac
printf '%s\n' "$version" | grep -Eq '^v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.[1-9][0-9]*)?$' || fail "请指定完整版本"
case "$(uname -s)" in Darwin) os=darwin ;; Linux) os=linux ;; *) fail "Windows 请使用 install.ps1" ;; esac
case "$(uname -m)" in arm64|aarch64) arch=arm64 ;; x86_64|amd64) arch=amd64 ;; *) fail "不支持当前 CPU 架构" ;; esac
asset="pivot-dev_${version}_${os}_${arch}.tar.gz"

case "$HOME" in /?*) ;; *) fail "无法确认用户目录" ;; esac
dest=$HOME/.local/bin
for dir in "$HOME/.local" "$dest"; do
  [ ! -L "$dir" ] || fail "安装目录不能是符号链接"
  [ -d "$dir" ] || mkdir "$dir"
done
target=$dest/pivot-dev
[ ! -L "$target" ] && { [ ! -e "$target" ] || [ -f "$target" ]; } || fail "安装目标必须是普通文件"
work=$(mktemp -d "$dest/.pivot-dev.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

download SHA256SUMS
expected=$(awk -v name="$asset" '$2 == name { count++; digest=$1; if ($0 != $1 "  " name) exit 1 }
  END { if (count!=1 || length(digest)!=64 || digest !~ /^[a-f0-9]+$/) exit 1; print digest }' "$work/SHA256SUMS") || fail "校验清单缺少唯一的当前平台附件"
download "$asset"
if command -v sha256sum >/dev/null; then
  actual=$(sha256sum < "$work/$asset")
else
  actual=$(shasum -a 256 < "$work/$asset")
fi
[ "${actual%% *}" = "$expected" ] || fail "安装包 SHA-256 不匹配"

# 只将指定条目输出到新文件，拒绝让归档中的路径或链接决定安装位置。
unset TAR_OPTIONS
[ "$(tar -tzf "$work/$asset")" = pivot-dev ] || fail "安装包条目不符"
tar -xOzf "$work/$asset" pivot-dev > "$work/pivot-dev"
chmod 700 "$work/pivot-dev"
info=$("$work/pivot-dev" version)
printf '%s\n' "$info" | awk -v version="$version" '
  NR == 1 && $0 == "pivot-dev " version { cli=1 }
  NR == 2 && $1 == "public" && NF==2 && length($2)==40 && $2 ~ /^[0-9a-f]+$/ { commit=1 }
  NR == 3 && $0 == "SDK " version { sdk=1 }
  END { if (NR!=3 || !cli || !commit || !sdk) exit 1 }' || fail "程序或 SDK 版本与请求不符"
mv -f "$work/pivot-dev" "$target"
printf '已安装 pivot-dev %s 到 %s\n' "$version" "$target"
