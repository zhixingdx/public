#!/usr/bin/env bash
# MinIO 社区版只发布源码。Go 校验模块，构建固定发布提交，并将许可证随镜像分发。
set -euo pipefail
case "${2:-2025-10-15}" in
  2025-10-15) server=minio@v0.0.0-20251015172955-9e49d5e7a648; server_stamp=2025-10-15T17:29:55Z; server_commit=9e49d5e7a648f00e26f2246f4dc28e6b07f8c84a ;;
  2025-04-22) server=minio@v0.0.0-20250422221226-0d7408fc9969; server_stamp=2025-04-22T22:12:26Z; server_commit=0d7408fc9969caf07de6a8c3a84f9fbb10a6739e ;;
  *) echo '未知的 MinIO 发布日期' >&2; exit 2 ;;
esac
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
export GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64
for spec in "$server" mc@v0.0.0-20250813083541-7394ce0dd2a8; do
  name=${spec%@*}
  src=$(go mod download -json "github.com/minio/$spec" | jq -er .Dir)
  case "$name" in
    minio) stamp=$server_stamp; commit=$server_commit ;;
    mc) stamp=2025-08-13T08:35:41Z; commit=7394ce0dd2a80935aded936b09fa12cbb3cb8096 ;;
  esac
  pkg="github.com/minio/$name/cmd"
  go -C "$src" build -mod=readonly -trimpath -ldflags "-s -w -X $pkg.Version=$stamp -X $pkg.ReleaseTag=RELEASE.${stamp//:/-} -X $pkg.CommitID=$commit" -o "$out/$name" .
  cp "$src/LICENSE" "$out/LICENSE-$name"
done
docker build --platform linux/amd64 --provenance=false -t "${1:?请提供本机镜像名}" -f - "$out" <<'DOCKER'
FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
COPY minio mc /usr/local/bin/
COPY LICENSE-minio LICENSE-mc /usr/share/licenses/minio/
ENTRYPOINT ["minio"]
DOCKER
