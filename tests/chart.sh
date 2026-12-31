#!/usr/bin/env bash
# 차트를 렌더링해 검사하고, 렌더링한 환경 변수와 설정 파일을 게이트가 받아들이는지 실행해 본다. 클러스터는 쓰지 않는다.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
values=tests/fixtures/chart-values.yaml
fail() { echo "실패: $*" >&2; exit 1; }
render() { helm template gate charts/bot-approval -n bots -f "$values" "$@"; }

helm lint --strict charts/bot-approval -f "$values" >"$tmp/lint" || { cat "$tmp/lint" >&2; exit 1; }
render >"$tmp/all.yaml"
get() { yq -Nr "select(.kind == \"$1\") | $2" "$tmp/all.yaml"; }
same() { [ "$2" = "$3" ] || fail "$1: $2, 원하는 값 $3"; }

# 받지 않아야 하는 값
refuse() {
  local want=$1; shift
  if render "$@" >/dev/null 2>"$tmp/err"; then fail "받아들임: $*"; fi
  grep -qF "$want" "$tmp/err" || { cat "$tmp/err" >&2; fail "다른 이유로 거부함: $*"; }
}
refuse image/tag --set image.tag=v1
refuse image/tag --set image.tag="latest@sha256:$(printf '0%.0s' $(seq 64))"
refuse proposalAPI/url --set proposalAPI.url=http://ontology.test
yq '.network.runtime.podLabels = {}' "$values" >"$tmp/empty-labels.yaml"
values=$tmp/empty-labels.yaml refuse network/runtime/podLabels
refuse secrets/seed/name --set secrets.seed.name=
refuse "'replicas' not allowed" --set replicas=2

same "들어오는 상대" "$(get NetworkPolicy '[.spec.ingress[].from[].podSelector.matchLabels[]] | join(",")')" ontology,bot-runtime
same "나가는 포트" "$(get NetworkPolicy '[.spec.egress[].ports[].port] | join(",")')" 53,53,8443,5432,4318
same "볼륨 이름" "$(render --set outbox.existingClaim=shared | yq -Nr 'select(.kind == "Deployment").spec.template.spec.volumes[0].persistentVolumeClaim.claimName')" shared
[ -z "$(render --set outbox.existingClaim=shared | yq 'select(.kind == "PersistentVolumeClaim")')" ] || fail "있는 볼륨을 적었는데 새로 만듦"
[ "$(get Deployment '.spec.template.metadata.annotations["checksum/config"]')" != \
  "$(render --set rules.close_issue.min_approvals=3 | yq -Nr 'select(.kind == "Deployment").spec.template.metadata.annotations["checksum/config"]')" ] || fail "규칙을 바꿔도 파드가 다시 뜨지 않음"

# 묶은 차트는 이미지 값을 따로 주지 않아도 고정한 이미지를 씀
pin=git-0123456789ab@sha256:$(printf 'a%.0s' $(seq 64))
sh scripts/package-chart.sh "$pin" "$tmp/out" >/dev/null
yq 'del(.image)' "$values" >"$tmp/no-image.yaml"
same "묶은 차트의 이미지" "$(helm template gate "$tmp"/out/bot-approval-0.1.0-git-0123456789ab.tgz -f "$tmp/no-image.yaml" |
  yq -Nr 'select(.kind == "Deployment").spec.template.spec.containers[0].image')" "ghcr.io/ai-workkit/bot-approval:$pin"

# 렌더링한 설정으로 게이트를 띄움. 설정이 틀리면 종료 코드 2, 다 맞고 DB에만 닿지 못하면 1
go build -o "$tmp/gate" ./cmd/approval-gate
mkdir -m 700 "$tmp/outbox"
mkdir "$tmp/config" "$tmp/ca"
for file in rules users owners; do get ConfigMap ".data[\"$file.json\"]" >"$tmp/config/$file.json"; done
for name in database proposal-api; do
  openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=chart-test -keyout "$tmp/key" -out "$tmp/ca/$name.crt" 2>/dev/null
done
hex=$(printf 'ab%.0s' $(seq 32))
other=$(printf 'cd%.0s' $(seq 32))
secret() {
  case $1 in
    CALLER_KEYS) printf '{"ontology":["%s"],"runtime":["%s"]}' "$hex" "$other" ;;
    SIGNING_SEED | PROPOSAL_API_KEY) printf '%s' "$hex" ;;
    PGPASSWORD) printf 'p w"%%' ;;
    *) fail "모르는 비밀값 $1" ;;
  esac
}
env=()
while IFS=$'\t' read -r name value; do
  [ -n "$name" ] || continue # yq는 다른 종류의 문서마다 빈 줄을 냄
  [ "$value" != SECRET ] || value=$(secret "$name")
  value=${value//\/etc\/approval/$tmp}
  [ "$name" != APPROVAL_OUTBOX_DIR ] || value=$tmp/outbox
  env+=("$name=$value")
done < <(get Deployment '.spec.template.spec.containers[0].env | explode(.) | .[] | [.name, .value // "SECRET"] | join("	")')
code=0
env -i "${env[@]}" "$tmp/gate" 2>"$tmp/log" || code=$?
if [ "$code" != 1 ] || ! grep -q 'runtime-pg-rw.test' "$tmp/log"; then
  cat "$tmp/log" >&2
  fail "게이트가 렌더링한 설정을 받지 않음(종료 코드 $code)"
fi
echo "차트 검사 통과"
