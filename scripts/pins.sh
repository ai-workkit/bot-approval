#!/bin/sh
# ontology의 고정 커밋에서 defs/actions.json을 만든다. --check는 저장소의 파일과 견주기만 한다.
# 만드는 방법은 bot-guard의 scripts/pins.sh와 같다. 다르면 실행기가 같은 버전의 카드를 다르게 만든다.
set -eu
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mode=${1-write}
case $mode in write | --check) ;; *) echo "사용: scripts/pins.sh [--check]" >&2; exit 2 ;; esac

git clone -q --bare --single-branch --branch main https://github.com/ai-workkit/ontology "$work/ontology"
: > "$work/lines"
# 마지막 줄에 개행이 없으면 read는 값을 채우고도 실패를 돌려준다.
while IFS= read -r commit || [ -n "$commit" ]; do
  printf '%s\n' "$commit" | grep -Eqx '[0-9a-f]{40}' || { echo "커밋 형식이 아님: $commit" >&2; exit 1; }
  # 포크의 커밋도 해시로 받아지므로 main에 있는 커밋인지 확인한다.
  git -C "$work/ontology" merge-base --is-ancestor "$commit" main || { echo "ontology main에 없는 커밋: $commit" >&2; exit 1; }
  mkdir "$work/$commit"
  git -C "$work/ontology" archive -o "$work/$commit.tar" "$commit" actions
  tar -xf "$work/$commit.tar" -C "$work/$commit"
  for file in "$work/$commit"/actions/*.yaml; do
    yq -o=json -I0 '.' "$file" > "$work/one.json"
    # 버전은 ontology의 lint actions와 같이 파일 바이트의 SHA-256 앞 16자다.
    jq -ce --arg v "$(shasum -a 256 "$file" | cut -c1-16)" '.version = $v' "$work/one.json" >> "$work/lines"
  done
done < defs/ontology-commits.txt
jq -se 'if length == 0 then error("정의가 없음") else unique_by([.id, .version]) end' "$work/lines" > "$work/actions.json"
if [ "$mode" = --check ]; then diff -u defs/actions.json "$work/actions.json"; else cp "$work/actions.json" defs/actions.json; fi
