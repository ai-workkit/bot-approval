#!/bin/sh
# 이미지 하나에 고정한 차트 묶음을 만든다. 저장소의 차트는 바꾸지 않는다.
# 사용: scripts/package-chart.sh <이미지 태그>@sha256:<다이제스트> <내보낼 폴더>
set -eu
cd "$(dirname "$0")/.."
tag=${1:?이미지 태그가 필요함} out=${2:?내보낼 폴더가 필요함}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp -R charts/bot-approval "$work/"
TAG=$tag yq -i '.image.tag = strenv(TAG)' "$work/bot-approval/values.yaml"
version=$(yq .version charts/bot-approval/Chart.yaml)-${tag%%@*}
helm package "$work/bot-approval" --version "$version" --app-version "${tag%%@*}" -d "$out"
