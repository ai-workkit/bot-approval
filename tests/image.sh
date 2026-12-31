#!/usr/bin/env bash
# 이미지를 만들어 그 안의 게이트로 제안 접수부터 승인 문서 발급까지 돌린다. 발행하지 않는다.
# 테스트 실행 파일도 같은 컨테이너에서 돌려 사용자, 읽기 전용 루트, 빈 이미지라는 조건이 배포와 같다.
set -euo pipefail
cd "$(dirname "$0")/.."
image=bot-approval-test:$$
trap 'docker image rm -f "$image" >/dev/null 2>&1 || true' EXIT

arch=$(docker version --format '{{.Server.Arch}}')
sh scripts/build-image.sh test "$arch" --load -q -t "$image" >/dev/null
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go test -c -o bin/image/gate.test ./cmd/approval-gate

run() { docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges "$@"; }

[ "$(docker image inspect -f '{{.Config.User}}' "$image")" = 65532:65532 ] || { echo "루트로 도는 이미지" >&2; exit 1; }
got=$(docker create "$image" | { read -r id; docker export "$id" | tar -tf - | grep -E '^(approval-|migrations/.)' | sort; docker rm "$id" >/dev/null; })
want=$(printf '%s\n' approval-gate approval-pubkey migrations/*.sql | sort)
[ "$got" = "$want" ] || { printf '이미지에 든 파일이 다름\n%s\n' "$got" >&2; exit 1; }

# --tmpfs의 기본 권한은 1777이라 다른 사용자가 읽는 볼륨과 같다
run --tmpfs /tmp -v "$PWD:/src:ro" -w /src/cmd/approval-gate -e TEST_GATE_BIN=/approval-gate \
  --entrypoint /src/bin/image/gate.test "$image" \
  -test.v -test.run '^(TestBinary_ProposeApproveSign|TestBinary_PrepareOutbox)$' | tee bin/image/test.log
[ "$(grep -c '^--- PASS' bin/image/test.log)" = 2 ] || { echo "두 테스트가 모두 돌지 않음" >&2; exit 1; }
