// Package defs는 ontology의 고정 커밋에서 만든 액션 유형 정의다.
package defs

import _ "embed" // actions.json을 실행 파일에 넣는다

// ActionsJSON은 scripts/pins.sh가 만든 정의 배열이다. 손으로 고치지 않는다.
//
//go:embed actions.json
var ActionsJSON []byte
