#!/usr/bin/env bash
# 仅创建一套新的本地 JWT 凭据。签发与验签各挂载一个文件，两者共用独立生成的范围密钥。
set -euo pipefail
umask 077

if (( $# > 1 )); then
  echo "用法：$0 [新建的输出目录]" >&2
  exit 2
fi
base=$(cd "$(dirname "$0")/.." && pwd)
target=${1:-${OIPIVOT_LOCAL_DIR:-"$base/.local"}/tenant-validity}
mkdir -p "$(dirname "$target")"
if ! mkdir -m 700 "$target"; then
  echo "无法创建凭据目录，请为新密钥指定一个不存在的目录。已有文件不会被覆盖。" >&2
  exit 1
fi

# 先导出验签公钥，再为两个 PEM 包追加相同的范围密钥。验签包不包含签名私钥。
openssl genpkey -algorithm ed25519 -out "$target/signer.pem"
openssl pkey -in "$target/signer.pem" -pubout -out "$target/verifier.pem"
scope=$(openssl rand -base64 32)
for file in "$target/signer.pem" "$target/verifier.pem"; do
  printf '%s\n' '-----BEGIN OIPIVOT TENANT SCOPE KEY-----' "$scope" '-----END OIPIVOT TENANT SCOPE KEY-----' >> "$file"
  # 容器内非 root 用户通过只读单文件挂载读取，宿主父目录只允许当前用户访问。
  chmod 444 "$file"
done
