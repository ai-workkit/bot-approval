#!/bin/sh
# 실행 파일을 만들어 이미지를 빌드한다.
# 사용: scripts/build-image.sh <버전> <아키텍처,...> <docker buildx build 인자>...
#   예: scripts/build-image.sh dev arm64 --load -t bot-approval:dev
set -eu
cd "$(dirname "$0")/.."
version=${1:?버전이 필요함} archs=${2:?아키텍처가 필요함}
shift 2
platforms=
for arch in $(echo "$archs" | tr , ' '); do
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version" \
    -o "bin/image/$arch/" ./cmd/approval-gate ./cmd/approval-pubkey
  platforms=$platforms${platforms:+,}linux/$arch
done
exec docker buildx build --platform "$platforms" --provenance=false "$@" .
