# bot-approval

봇의 변경 제안을 사람이 버튼으로 승인했는지 확인하고 승인 문서에 서명하는 게이트다.

- 봇은 쓰기 열쇠를 갖지 않는다
- 실행 열쇠는 `bot-guard` 실행기로 옮긴다
- 실행기는 이 저장소의 서명을 검증한 승인만 실행한다
- 다른 봇 저장소보다 작게 유지하고 리뷰를 더 엄하게 한다

## 구조와 기술

<!-- archdeck:figure -->
<a href="README-diagrams/bot-approval-tech.svg#gh-light-mode-only"><img alt="bot-approval의 구조와 기술" src="README-diagrams/bot-approval-tech.svg"></a><a href="README-diagrams/bot-approval-tech.dark.svg#gh-dark-mode-only" style="display:none"><img alt="bot-approval의 구조와 기술" src="README-diagrams/bot-approval-tech.dark.svg"></a>

<details><summary>dg</summary>

```dg
fig bot-approval-tech "bot-approval의 구조와 기술" box=row
cols a b c d e
rows r1 r2 r3
node onto "온톨로지" "제안, 역할, 규칙 API" icon=graph col=a row=r1
node click "bot-runtime 관문" "Slack 버튼 클릭" icon=gateway col=a row=r2
node http "HTTP API" "Go net/http, HMAC-SHA256" icon=endpoint col=b row=r2
node card "승인 카드" "Slack Block Kit" icon=screen col=b row=r3
node rec "실행 기록" "OpenTelemetry Go SDK" icon=metrics col=c row=r1
node gate "승인 규칙" "Go, 액션 정의 JSON" icon=approve col=c row=r2
node store "승인 상태" "Postgres(pgx), SQLite" icon=storage col=c row=r3
node sign "승인 문서 서명" "Ed25519(표준 라이브러리)" icon=key col=d row=r2
node otel "OTel Collector" "trace 수집" icon=sink col=e row=r1
node guard "bot-guard" "문서를 검증하고 실행" icon=server col=e row=r2
zone own "approval-gate" kind=ours : http card rec gate store sign
onto -> http "HTTPS" k=ctrl end=both
click -> http "HTTP" k=ctrl
http -> gate
http -> card
gate -> store "SQL"
gate -> rec
gate -> sign
rec -> otel "OTLP" k=ctrl
sign -> guard "JSON 파일" k=ctrl
legend line data "처리와 저장"
legend line ctrl "운영 전"
```

</details>
<!-- /archdeck:figure -->

- 온톨로지와는 양쪽으로 부른다. 온톨로지가 제안을 접수시키고, 게이트는 제안의 내용과 승인자의 역할, 서명 직전의 규칙을 온톨로지에 묻는다
- 「운영 전」은 코드는 있지만 아직 배포하지 않은 연결이다. 폴더의 승인 문서를 `bot-guard`에 넘기는 쪽은 아직 없다

| 무엇 | 기술 | 쓰는 곳 |
|---|---|---|
| 언어와 HTTP | Go, 표준 라이브러리 `net/http` | `cmd/approval-gate`, `internal/service` |
| 서비스 사이 요청 서명 | HMAC-SHA256 | `reqauth/` |
| 승인 문서 서명 | Ed25519(`crypto/ed25519`) | `signature/`, `cmd/approval-pubkey` |
| 승인 상태(운영) | Postgres, `pgx` | `approval/pgstore`, `migrations/` |
| 승인 상태(로컬) | SQLite, `modernc.org/sqlite`(cgo 없음) | `approval/sqlitestore` |
| 승인 카드와 버튼 | Slack Block Kit | `card/`, `slackcb/` |
| 실행 기록 | OpenTelemetry, OTLP/HTTP(`bot-record`의 `otelrecord`) | `botrecord/`, `cmd/approval-gate` |
| 액션 정의 | 온톨로지의 고정 커밋에서 만든 JSON | `defs/` |
| 이미지와 배포 | `scratch` 이미지, Helm 차트(아직 발행하지 않음) | `Dockerfile`, `charts/` |

## 역할 변화

| 일 | `bot-guard` 이전 | 지금 |
|---|---|---|
| 승인 규칙(승인자, 자기 승인 금지, N인, 만료, SHA 묶기) | 이 저장소 | 이 저장소 |
| 승인 문서 서명(ed25519) | 이 저장소 | 이 저장소 |
| 쓰기 열쇠 보관과 실행, readback | 이 저장소 핸들러 | `bot-guard` 실행기 |

- 변경을 직접 실행하는 핸들러는 `ipblock` 하나 남았다. `bot-guard`에 같은 동작(`block_ip`)이 생겼고(`ai-workkit/bot-guard#20`) `approval-gate`는 `ipblock`을 쓰지 않는다
- 기록 형식과 제안 형식(`{action, target, reason}`)은 `bot-record` 저장소를 따른다

## 게이트가 지키는 것

- 승인자 재확인: 카드를 만든 시점이 아니라 누른 시점에 역할을 다시 본다. `approval-gate`는 클릭마다 온톨로지에 묻고 답이 없으면 거부한다.
- 자기 승인 금지: 제안을 요청한 사람은 승인할 수 없다.
- 커밋 SHA 묶기: 승인은 제안이 만들어진 커밋에만 유효하다.
- 만료: 기한이 지난 제안은 승인할 수 없다.
- N인 승인: 서로 다른 승인자가 정해진 수만큼 눌러야 한다(차단은 2인).
- 1회 실행: 같은 제안은 한 번만 실행한다. 실패해도 다시 실행하지 않고 새 제안을 만든다.
- 인자 재검증: 실행 직전에 핸들러의 검사기가 대상 값을 다시 본다.

## 아직 없는 것

- 거절 이유를 고르는 카드(`APPROVAL_REJECT_REASONS`)를 실행기가 받는 것. `bot-guard`와 `bot-runtime`이 템플릿 2를 받기 전에는 켤 수 없음(아래 「거절 이유」)
- 승인 전에 보이는 근거를 누른 사람에게 보내는 `bot-runtime` 쪽. 없어서 `APPROVAL_SHOW_EVIDENCE`를 켤 수 없음
- `post_review_comment`의 정책 승인(#15). 확인하는 코드는 있으나 온톨로지가 첨부 내용을 저장하지 않아 첨부를 읽는 규칙 둘(`paths_changed`, `comment_count`)을 돌리지 못함. 켜도 접수가 늘 `proposal_unavailable`로 거부됨
- 실행 결과 알림(`Worker.Report` 훅만 있음). 승인 카드와 버튼 결과는 `bot-runtime` 게시기가 올림
- 승인 문서 폴더를 읽어 실행하는 `bot-guard` 명령. 지금은 `bot-guard exec run`에 문서를 하나씩 넘겨야 함
- 발행한 컨테이너 이미지와 OCI 차트. 만드는 코드와 발행 워크플로는 있고 아직 발행하지 않음(아래 「이미지와 차트」)
- 실제 온톨로지와 맞대어 본 서명 직전 확인(#13). `GET /v1/proposals/<ID>/sign-check`는 온톨로지에 있으나 여기서는 가짜 서버로만 시험함
- 파라미터의 필수 여부와 범위 확인(#13)
- `bind_sha`가 있는 액션(`open_pr`, `post_review_comment`, `promote_deploy`, `rollback_deploy`)의 실제 승인(#13). 사람이 승인하는 셋은 `sign_check`를 켜면 게이트가 접수하지만, 온톨로지가 대상 저장소의 지금 커밋을 몰라 제안을 먼저 거부하고 아래 소유 팀도 없어 승인까지 가지 못함
- 이슈 밖의 `role_scope: target_owner` 액션(`open_pr`, `promote_deploy`, `mute_alert`, `dismiss_review_comment` 등)의 승인(#13). 소유 팀을 찾을 곳이 없어 클릭을 `owner_unknown`으로 거부함
- 실제 차단 장치 연동, 만료 지난 항목 청소와 해제, 배포 승인·이슈 생성 실행: `bot-guard` 실행기 담당

## 저장소

게이트는 `approval.Store`를 쓴다.

- DB에는 승인 상태와 1회 실행 표시만 둔다. 제안 내용(`action`, `target`, `reason`, 요청자, `bound_sha`, `trace_parent`)의 원본은 온톨로지 제안 기록이다
- 예외는 게시기가 실행하는 액션의 승인 문서다. 읽어 갈 때까지 따로 두고 기한이 지나면 지운다. 아래 「게시기가 읽는 승인 문서」
- 구현: 메모리(`approval.NewMemStore`, 제안을 통째로 담고 단위 시험에만 씀), 상태 저장소(`approval.StateStore`)인 SQLite(`approval/sqlitestore`)와 Postgres(`approval/pgstore`)
- 상태 저장소는 `approval.NewJoinedStore`로 제안 원본(`approval.ProposalSource`)과 묶어 게이트에 넣는다. 원본을 읽는 HTTP 구현은 `approval-gate`가 쓴다(`internal/proposalapi`)
- 상태에 담는 값: 제안 ID, 필요한 승인 수, 기한, 카드 해시, 내용 해시, 승인자, 거절, 선점, 실행 결과, 전달 실패, 온톨로지에 보낸 결정의 수. 승인 수·기한·카드 해시는 접수 때 값을 쓴다
- 원본 내용의 해시가 접수 때와 다르면 `ErrProposalChanged`, 원본을 읽지 못하면 `ErrProposalUnavailable`이다. 둘 다 승인 상태를 바꾸지 않는다
- SQLite와 Postgres는 재시작 뒤에도 선점한 제안을 다시 실행하지 않는다
- SQLite 옛 판 파일은 `Open`이 판 6으로 올린다. 판 1·2 파일에서는 제안 내용 열을 지운다. 내용 해시가 생기기 전 제안은 승인되지 않는다

```go
states, err := sqlitestore.Open("/var/lib/bot-approval/approval.db")
if err != nil {
	return err
}
store, err := approval.NewJoinedStore(states, source) // source는 approval.ProposalSource
if err != nil {
	return err
}
gate := approval.New(store, nil)
```

Postgres는 여러 프로세스가 같은 상태를 쓸 때 고른다.

- 표는 `migrations/`의 SQL을 마이그레이션 역할로 번호순으로 먼저 적용한다. 서비스는 DDL을 실행하지 않고, 표나 열(`0002_approval_card.sql`, `0003_approval_content_hash.sql`, `0005_approval_role.sql`, `0006_approval_decisions.sql`)이 없으면 `Open`이 실패한다
- `0003_approval_content_hash.sql`은 내용 해시 열을 더하고, `0004_drop_proposal_content.sql`은 제안 내용 열을 지운다. `0005_approval_role.sql`은 승인자가 클릭할 때 가졌던 역할(`role_at_decision`) 열을, `0006_approval_decisions.sql`은 결정을 온톨로지에 보내는 데 필요한 열을 더한다. `0007_approval_envelopes.sql`은 게시기가 읽을 승인 문서의 테이블을 만든다. 이 테이블은 `APPROVAL_ENVELOPE_API=true`일 때만 있어야 한다. `0008_approval_reject_reason.sql`은 거절하며 고른 이유의 열(`rejected_reason`)을 더한다
- 열이나 표를 지우는 파일은 첫 SQL 앞에 `-- bot-migrate: contract after=<번호>`를 적는다. 없으면 배포 도구 `bot-migrate`가 적용을 거부한다([마이그레이션 계약](https://github.com/ai-workkit/bot-deploy/blob/main/docs/design/tasks/dp-migrate.md))
- 서비스 역할에 필요한 권한

| 표 | 권한 |
|---|---|
| `approval_proposals` | `SELECT`, `INSERT`, `UPDATE (rejected_by, rejected_role, rejected_at, claimed_at, finished_at, run_err, delivery_failed_at, decisions_done, decision_refusal)`. `APPROVAL_REJECT_REASONS=true`면 `UPDATE (rejected_reason)`도 필요 |
| `approval_approvers` | `SELECT`, `INSERT` |
| `approval_envelopes` | `SELECT`, `INSERT`, `DELETE`. `APPROVAL_ENVELOPE_API=true`일 때만 필요 |

- 같은 제안의 승인·거절은 제안 행 잠금(`FOR UPDATE`, read committed 고정)으로 줄 세운다
- 커밋이 오류로 끝나면 선점이 남았는지 알 수 없어 실행하지 않는다

```go
states, err := pgstore.Open(ctx, dsn) // dsn은 설정으로 받는다
if err != nil {
	return err
}
defer states.Close()
store, err := approval.NewJoinedStore(states, source)
if err != nil {
	return err
}
gate := approval.New(store, nil)
```

## approval-gate 실행

`cmd/approval-gate`가 게이트, 저장소, 카드, 서명을 조립해 띄운다. 제안 접수와 버튼 전달을 HTTP로 받고, 승인 수가 찬 제안의 승인 문서를 `bot-guard`가 읽을 폴더에 쓴다. 게시기가 실행하는 액션의 문서는 폴더 대신 API로 내준다. HTTP 인터페이스와 요청 서명은 [docs/gate-api.md](docs/gate-api.md).

```sh
go build -ldflags "-X main.version=v0.1.0" ./cmd/approval-gate
APPROVAL_LISTEN=127.0.0.1:20080 APPROVAL_STORE=sqlite ... ./approval-gate
```

설정은 환경 변수로 받는다. 빈 값은 없는 것으로 보고, 표에 없는 `APPROVAL_` 키가 있으면 시작하지 않는다.

| 키 | 필수 | 형식 |
|---|---|---|
| `APPROVAL_LISTEN` | 예 | `<주소>:<포트>` |
| `APPROVAL_STORE` | 예 | `sqlite`(로컬), `postgres`(운영) |
| `APPROVAL_SQLITE_PATH` | `sqlite`일 때 | 파일 경로 |
| `APPROVAL_DATABASE_URL_FILE`, `_ENV` | `postgres`일 때 하나 | 비밀값. 접속 문자열. `sslmode=verify-full`(루프백·유닉스 소켓은 예외) |
| `APPROVAL_KEY_ID` | 예 | 서명 키 이름 |
| `APPROVAL_SEED_FILE`, `_ENV` | 하나 | 비밀값. 서명 시드 |
| `APPROVAL_MAX_TTL_SECS` | 예 | 1~86400. `guard.toml`의 `max_ttl_secs` 이하 |
| `APPROVAL_RULES_FILE` | 예 | 켤 액션과 승인 규칙 |
| `APPROVAL_USERS_FILE` | 예 | Slack 사용자와 사람 ID |
| `APPROVAL_OWNERS_FILE` | `role_scope: target_owner`인 액션을 켤 때 | 이슈 대상의 소유 팀 |
| `APPROVAL_SLACK_APP_ID` | 예 | 승인 앱의 `api_app_id` |
| `APPROVAL_CALLER_KEYS_FILE`, `_ENV` | 하나 | 비밀값. `{"ontology":["<16진 64자>"],"runtime":["<16진 64자>"]}` |
| `APPROVAL_PROPOSAL_API_URL` | 예 | 온톨로지 API 주소. 제안과 `close_issue`의 이슈를 읽고 승인자의 역할을 확인함. `https://...`(루프백만 `http`) |
| `APPROVAL_PROPOSAL_API_KEY_FILE`, `_ENV` | 하나 | 비밀값. 16진 64자 |
| `APPROVAL_PROPOSAL_API_CA_FILE` | 아니오 | PEM. 사내 CA |
| `APPROVAL_OUTBOX_DIR` | 예 | 있는 폴더. 다른 사용자(other) 권한 없음 |
| `APPROVAL_OTLP_TRACES_URL` | 예 | traces 경로까지 적은 주소 |
| `APPROVAL_SEND_DECISIONS` | 아니오 | `true`, `false`(기본). 결정을 온톨로지에 보냄. 아래 「결정 보내기」 |
| `APPROVAL_ENVELOPE_API` | 아니오 | `true`, `false`(기본). 게시기가 실행하는 액션의 승인 문서를 저장하고 API로 내줌. 아래 「게시기가 읽는 승인 문서」 |
| `APPROVAL_SHOW_EVIDENCE` | 아니오 | `true`, `false`(기본). 승인하기 전에 근거의 지금 값과 제안 때 값을 누른 사람에게만 보임. 아래 「승인 전에 보이는 근거」 |
| `APPROVAL_REJECT_REASONS` | 아니오 | `true`, `false`(기본). 새로 접수하는 제안의 카드에서 이유를 골라 거절함. 아래 「거절 이유」 |

- `_ENV`는 값을 담은 다른 환경 변수의 이름이고 `APPROVAL_`로 시작하지 않는다
- `_FILE`은 소유자만 읽는 일반 파일(0600)이어야 한다
- 종료 코드: 0 정상 종료(`SIGTERM`, `SIGINT`), 2 설정 오류, 1 그 밖의 실패
- 로그는 표준 오류에 JSON 한 줄씩. 본문, `reason`, 인자, 비밀값은 남기지 않는다

설정 파일은 JSON이고 모르는 필드와 중복 키를 거부한다.

| 파일 | 예 | 검사 |
|---|---|---|
| 규칙 | `{"create_issue":{"min_approvals":1,"skip_sign_rules":true}}` | 아래 「액션 정의」 |
| 사용자 | `{"T0001/U0001":"person:alice"}` | 값은 `person:<id>` |
| 소유 팀 | `{"jira_project_owners":{"PROJ":"team:devex"},"repo_owned_by":{"ai-workkit/bot-guard":"team:devex"}}` | 저장소는 `<소유자>/<저장소>`, Jira는 프로젝트 키, 팀은 `team:<slug>`. 팀의 구성원은 적지 않음 |

사용자 파일의 `person:<id>`는 접두사까지 128바이트 이하이고 제어 문자와 쉼표가 없어야 한다. 승인 문서의 승인자 규칙([docs/approval-v2.md](docs/approval-v2.md))과 같고, 어긋나면 시작하지 않는다.

### 액션 정의

승인 조건의 원본은 `ai-workkit/ontology`의 `actions/`다. `defs/actions.json`은 고정한 커밋에서 만든 사본이고 실행 파일에 들어간다. 설정으로 바꾸지 못한다.

| 정의의 `submission` | 게이트가 하는 일 |
|---|---|
| `approvals` | 필요한 승인 수의 하한. 규칙 파일의 `min_approvals`로 올릴 수만 있음 |
| `approver_roles` | 클릭한 사람이 이 중 하나를 가져야 함. 사람 승인이 있는 정의에 비어 있으면 시작하지 않음 |
| `role_scope` | `target_owner`면 대상의 소유 팀 안의 역할만 셈 |
| `self_approval`, `distinct` | `forbid`, `true`만 받음. 게이트는 자기 승인과 같은 사람의 두 번째 승인을 늘 거부함 |
| `bind_sha` | `none`이 아니면 규칙 파일에 `sign_check`를 적은 액션만 접수함. 클릭할 때마다 지금 커밋을 읽어 제안의 `bound_sha`와 다르면 거부함. 아래 「서명 직전 확인」 |
| `expires_in` | 접수한 때부터의 기한 상한. 제안의 기한이 더 길면 줄임 |

- 규칙 파일에 적은 액션만 켜진다. 나머지 정의의 제안은 `unknown_action`
- 시작하지 않는 경우: 정의에 없는 액션, `min_approvals`가 정의의 `approvals`보다 적거나 16을 넘음, `risk: high`인데 정의의 승인 수가 2 미만, `post_review_comment` 밖의 정의가 `approvals: 0`
- `sign` 단계 규칙이 있는 액션은 `"sign_check":true`나 `"skip_sign_rules":true` 가운데 하나를 적어야 켜진다. 앞은 클릭할 때마다 규칙을 확인하고, 뒤는 규칙을 돌리지 않고 승인받는다는 것을 알고 켰다는 표시다. 둘을 함께 적거나, 건너뛸 규칙이 없는데 뒤를 적거나, 확인할 규칙도 커밋도 없는데 앞을 적으면 시작하지 않는다
- 사람 승인이 없는 `post_review_comment`는 `"min_approvals":0`만 받는다. `APPROVAL_ENVELOPE_API=true`가 없으면 시작하지 않고, 켜도 지금은 서명되지 않는다(아래 「정책 승인」)

정의를 바꿀 때:

- `defs/ontology-commits.txt`에 `ontology` main의 커밋을 한 줄에 하나 적고 `sh scripts/pins.sh`로 `defs/actions.json`을 만든다. 손으로 고치지 않는다. `yq`(mikefarah 4), `jq` 1.7 이상, 네트워크가 필요하다
- 커밋 목록은 `bot-guard`의 `defs/ontology-commits.txt`와 같게 둔다. 다르면 실행기가 `unknown_action_type`으로 거부하는 문서를 낼 수 있다
- `TestDefinitions_Pinned`의 표를 함께 고친다. CI는 `sh scripts/pins.sh --check`로 사본을 다시 만들어 견준다

### 서명 직전 확인

규칙 파일에 `"sign_check":true`를 적은 액션은 승인 클릭마다 온톨로지의 `GET /v1/proposals/<ID>/sign-check`에 묻는다(`internal/service/signcheck.go`, `internal/proposalapi/signcheck.go`). 승인 수를 채우는 마지막 클릭도 같으므로 서명은 늘 방금 확인한 제안에만 한다. 형식은 [docs/gate-api.md](docs/gate-api.md) 「서명 직전 확인 API」.

- 지금 커밋이 `bound_sha`와 다르면 `sha_mismatch`, 정의의 `sign` 단계 규칙에 어긋나면 `sign_rule_refused`로 거부한다
- 무응답, 오래된 값(`stale`), 다른 버전의 정의로 한 판정, 정의에 있는데 돌리지 않은 규칙, 커밋이 필요한데 빈 커밋은 모두 `sign_check_unavailable`이다. 확인하지 못한 것을 통과로 보지 않는다
- 어느 쪽이든 승인으로 세지 않고 제안은 그대로 둔다. 앞에서 받은 승인도 남아 다시 누를 수 있다
- 기한, 카드, 자기 승인, 역할, 중복을 통과한 클릭만 묻는다. 이미 승인한 사람의 클릭은 `duplicate_click`이다. 거절과 근거를 보이기만 하는 클릭은 묻지 않는다
- 확인하는 동안 제안의 기한이 지났으면 `expired`, 클릭의 기한 10초에서 남은 시간이 5초보다 적으면 `sign_check_unavailable`이고 선점하지 않는다. 선점한 뒤에 시간이 모자라면 제안이 서명 실패로 끝난다
- 어긋난 규칙의 ID는 요청 로그의 `sign_rule`에 남는다
- 확인한 뒤 서명하기까지의 짧은 사이에 바뀐 커밋은 잡지 못한다. 실행기가 실행 직전에 문서의 `bound_sha`를 지금 커밋과 견준다
- 정책 승인은 이 설정을 쓰지 않는다. 같은 API에 늘 묻고 같은 기준으로 본다(아래 「정책 승인」)

### 정책 승인

`post_review_comment`는 사람 클릭 없이 정책이 승인한다. 승인자는 `policy:post_review_comment@<버전>` 하나다. 이 액션 밖에서는 정의나 규칙 파일이 승인 수 0을 적어도 시작하지 않고, 게이트(`Gate.ApprovePolicy`)와 서명자(`Signer.IssuePolicy`)도 각각 거부한다. 허용 액션은 상수이고 설정으로 늘리지 못한다.

- 접수할 때 `service.PolicyChecker`가 정의의 `sign` 단계 규칙을 모두 돌리고 지금 커밋을 읽는다. 규칙에 어긋나거나 확인하지 못하면 승인하지 않는다. `skip_sign_rules`는 쓸 수 없다
- 기한, 커밋, 카드, 거절, 1회 실행은 사람 승인과 같은 검사를 거친다. `bound_sha`가 없는 제안은 받지 않는다
- 사람은 이 제안을 승인하지도 거절하지도 못한다(`not_allowed`)
- 승인자는 다른 승인과 같은 표에 남고, 접수 응답의 `message`에는 버튼이 없다
- `approval-gate`는 온톨로지의 `sign-check`에 묻는다. 돌리지 않은 규칙이 하나라도 있거나, 답이 없거나, `stale`이면 `proposal_unavailable`이고 서명하지 않는다. 기준은 위 「서명 직전 확인」과 같고, 확인을 시작하고 10초인 기한에서 7초가 남아 있어야 한다
- **지금은 켜도 늘 거부된다.** 온톨로지는 첨부의 해시만 저장해 첨부를 읽는 규칙 둘(`paths_changed`, `comment_count`)을 돌리지 못하고 `checked`에서 뺀다. 온톨로지가 이 규칙을 돌리게 되면 켜 둔 곳에서는 게이트를 바꾸지 않아도 서명이 시작된다. 켤지는 #15에서 정한다

### 클릭 시점의 역할

승인과 거절 클릭마다 온톨로지의 `POST /v1/authz/role-check`에 묻는다(`internal/proposalapi/role.go`). 답을 캐시하지 않으므로 역할을 회수하면 다음 클릭부터 거부된다.

- 묻는 값: 클릭한 사람, 정의의 `approver_roles`, 소유 팀(`role_scope: target_owner`일 때). 요청과 응답 형식은 [docs/gate-api.md](docs/gate-api.md) 「역할 확인 API」
- 200이고 `allowed`가 참이며 `role`이 물어본 역할일 때만 받는다. `allowed`가 거짓이면 `not_allowed`, 무응답과 그 밖의 응답은 `role_unavailable`이고 승인도 거절도 되지 않는다. 다시 누를 수 있다
- 확인한 역할은 승인자와 함께 저장하고(`role_at_decision`), 승인과 거절의 실행 기록에 `bot.role_at_decision`으로 남긴다. 거절의 역할은 제안 행의 `rejected_role`에 저장한다

### 승인 전에 보이는 근거

`APPROVAL_SHOW_EVIDENCE=true`면 카드의 승인 버튼을 누른 사람에게 근거를 먼저 보이고, 그 글의 버튼을 눌러야 승인한다(`internal/service/evidence.go`, `card/evidence.go`). 형식은 [docs/gate-api.md](docs/gate-api.md) 「승인 전에 보이는 근거」.

- 근거는 누른 사람이 온톨로지에서 볼 수 있는 만큼만 온다. 방에 올리는 카드에는 넣지 않고 누른 사람에게만 보이는 글로 답한다. 보내는 것은 관문 쪽이고 이 서비스는 Slack 토큰을 갖지 않는다
- 바뀐 속성은 지금 값과 제안 때 값을 함께, 지워진 객체는 제안 때 값만 보인다. 볼 수 없는 근거는 「없거나 볼 수 없음」으로만, 오래된 근거와 값이 빠진 속성은 그렇다고 적는다. 바뀐 근거를 먼저 보인다
- 값 하나는 500바이트, 근거 전체는 24000바이트까지 보이고 줄인 곳을 글로 알린다
- 누를 때 근거를 다시 읽는다. 본 뒤에 바뀌었거나 다른 사람이 본 버튼이면 승인하지 않고 다시 보인다
- 근거를 읽지 못하면 `evidence_unavailable`이고 승인하지 않는다. 거절은 근거를 기다리지 않는다
- 볼 수 없는 근거나 바뀐 근거가 있어도 승인을 막지는 않는다. 승인 규칙, 역할 확인, 승인 문서는 켜지 않은 때와 같다
- 근거의 값은 로그와 DB에 남기지 않는다
- 켜기 전에 온톨로지가 `viewer`를 아는 판이어야 하고, 관문 쪽이 `confirm` 답을 누른 사람에게 보낼 수 있어야 한다. 지금 `bot-runtime`에는 그 코드가 없다. 먼저 켜면 아무도 승인할 수 없다

### 거절 이유

`APPROVAL_REJECT_REASONS=true`면 새로 접수하는 제안의 카드에 「거절」 버튼 대신 「거절(이유 고르기)」 메뉴가 나오고, 고르는 순간 거절된다(`card/reason.go`). 봇의 제안이 왜 틀렸는지 세려는 것이다.

| 코드 | 카드의 글 |
|---|---|
| `wrong_target` | 대상이 틀림 |
| `weak_evidence` | 근거가 틀리거나 모자람 |
| `already_done` | 이미 처리함 |
| `not_needed` | 필요 없음 |
| `bad_timing` | 지금은 안 됨 |
| `other` | 그 밖 |

- 이 코드만 받는다. 모르는 코드는 400 `bad_request`이고 거절되지 않는다. 사람이 쓴 글은 받지 않는다
- 이유는 `rejected_reason`에 저장하고 결정 기록의 `refusal`과 `rejected` 사건의 `bot.refusal`로 보낸다. 첫 거절의 이유만 남는다
- 권한, 카드 해시와 제안 ID의 형식 검사는 거절 버튼과 같다
- 이 카드는 템플릿 2다. 설정을 바꿔도 이미 올린 카드는 그때의 템플릿으로 승인, 거절, 서명된다. 정책 승인과 ID가 71바이트를 넘는 제안은 켜도 템플릿 1이다(Slack의 `option.value`가 150자까지)
- 켜는 순서: `0008`을 적용하고 `rejected_reason`의 `UPDATE` 권한을 줌 → 온톨로지가 `rejected`의 `refusal`을 받음 → `bot-guard`와 `bot-runtime`이 템플릿 2를 받음 → 켬. 권한이 없으면 시작하지 않는다. 나머지 셋은 게이트가 알 수 없다
- 온톨로지가 먼저가 아니면 그 결정을 `bad_request`로 거부한다. 게이트는 이유를 빼고 한 번 더 보내 거절은 남긴다. 그 거절의 이유는 이 DB와 실행 기록에만 있다
- `bot-guard`가 먼저가 아니면 승인한 문서를 실행기가 `invalid_field`로 거부하고, `bot-runtime`이 먼저가 아니면 카드가 올라가지 않는다
- 이 기능이 없는 판으로 되돌릴 때는 먼저 끄고, 템플릿 2로 올린 제안이 끝나기를 기다린다. 옛 판은 그 카드를 승인도 거절도 못 한다

### 결정 보내기

`APPROVAL_SEND_DECISIONS=true`면 승인, 거절, 서명, 실패를 하나씩 온톨로지의 `POST /v1/proposals/<ID>/decisions`에 보낸다(`internal/service/decisions.go`). 주소와 키는 제안 API와 같고 형식은 [docs/gate-api.md](docs/gate-api.md) 「결정 기록 API」.

- 보낼 결정을 따로 저장하지 않는다. 승인 상태에서 만들고(`approval.State.Decisions`), 어디까지 보냈는지만 `decisions_done`에 센다. 결정을 커밋한 것이 곧 보낼 것을 적은 것이라 온톨로지가 멈추거나 프로세스가 죽어도 빠지지 않는다
- 승인과 서명은 보내기를 기다리지 않는다. 보내기에 실패해도 클릭의 결과와 승인 문서는 같다
- 시작할 때, 클릭 뒤, 30초마다 남은 것을 보낸다. 제안 안에서는 일어난 순서대로 보내고 앞의 것이 실패하면 뒤의 것은 기다린다. 잇따라 세 제안이 실패하면 다음 차례까지 쉰다
- 보냈다고 적기 전에 죽으면 같은 결정을 다시 보낸다. 복제본 둘이 함께 보낼 수도 있다. 온톨로지가 하나로 기록한다
- 온톨로지가 `bad_request`, `unknown_proposal`, `proposal_closed`, `too_large`로 답하면 다시 보내지 않는다. 오류 로그와 `decision_refusal`에 남기고 다음 결정으로 넘어간다. 그 밖의 오류(무응답, 401, 403, 5xx, 코드가 없는 404)는 다시 보낸다
- 원인을 고친 뒤 다시 보내려면 그 제안의 `decisions_done`을 0으로 바꾼다. 이미 기록한 결정은 늘지 않는다
- 켜지 않으면 보내지 않고 시작할 때 한 번 알린다. 결정은 DB에 남으므로 나중에 켜면 밀린 것부터 보낸다. 온톨로지에 없는 옛 제안은 `unknown_proposal`, 역할 열이 생기기 전의 결정은 `bad_request`로 한 번 남고 끝난다
- 서명한 문서를 넘기지 못한 제안은 `signed` 뒤에 `failed`(`delivery_failed`)를 보낸다
- 선점한 뒤 결과를 적지 못한 제안(그 사이에 죽음, DB 오류)은 서명했는지 알 수 없어 승인까지만 보낸다. 온톨로지에서는 실행 결과가 오거나 기한이 지날 때까지 `pending`이다

### 게시기가 읽는 승인 문서

정의의 `executor`가 `publisher`인 액션(지금은 `post_review_comment`)은 `bot-guard`가 아니라 `bot-runtime`의 게시기가 실행한다. `APPROVAL_ENVELOPE_API=true`면 이 액션의 승인 문서를 저장하고 `GET /v1/approvals/<제안 ID>/envelope`로 내준다. 호출자는 `runtime`뿐이고 형식은 [docs/gate-api.md](docs/gate-api.md).

- 서명 결과와 승인 문서를 한 트랜잭션에 저장한다. 저장한 뒤 넘기기 전에 프로세스가 죽어도 다시 읽는다. 저장하지 못하면 `sign_failed`이고 새 제안이 필요하다
- 이 액션의 문서는 `APPROVAL_OUTBOX_DIR`에 쓰지 않는다. `executor`가 `guard`인 액션의 문서는 저장하지 않으므로 이 API로 나가지 않는다
- 내줄 때 서명, 기한, 제안 ID, 지금 정의의 `executor`를 다시 본다
- 보관 기간은 제안 기한에 1분을 더한 때까지다. 시작할 때와 1분마다 지운다. API는 기한이 지나면 바로 `expired`로 답한다. 승인 상태와 1회 실행 표시는 남는다
- 켜지 않으면 `executor`가 `publisher`인 액션을 규칙 파일에 적었을 때 시작하지 않는다
- 켜기 전에 `0007_approval_envelopes.sql`을 적용하고 위 표의 권한을 준다. 하나라도 빠지면 시작하지 않는다
- 끄면 지우는 일도 멈춘다. 끈 뒤에는 마이그레이션 역할로 `DELETE FROM approval_envelopes`를 실행한다

### 이슈 대상의 소유 팀

이슈 액션(`create_issue`, `close_issue`)은 대상의 소유 팀에서 `approver_roles`를 가진 사람만 승인하거나 거절한다.

- 소유 팀을 찾는 순서는 `ai-workkit/ontology`의 `docs/design/domain-ontology.md` 「Issue의 소유 팀」을 따른다. `jira_project_owners`는 그 문서의 `config.jira_project_owners`다
- 어느 단계든 값이 없으면 `owner_unknown`으로 거부한다. 저장소 이름은 대소문자까지 같아야 한다
- `close_issue`는 클릭할 때마다 온톨로지에서 `Issue` 객체를 읽어 소유 팀을 찾는다(`internal/proposalapi`). 주소, 키, CA는 제안 API와 같은 설정을 쓰고 형식은 [docs/gate-api.md](docs/gate-api.md) 「이슈 조회 API 응답 형식」이다
- 온톨로지에 없는 이슈는 `owner_unknown`으로 거부한다. 응답이 없거나 형식이 틀리거나 신선도 목표를 넘긴(`stale`) 이슈는 `role_unavailable`이고 다시 누를 수 있다
- `repo_owned_by`는 온톨로지에서 저장소의 소유 팀을 읽는 API가 생기기 전까지 쓰는 사본이다. CODEOWNERS가 바뀌면 파일을 고치고 재시작한다. 팀의 구성원이 바뀌는 것은 온톨로지가 안다

## 이미지와 차트

| 파일 | 하는 일 |
|---|---|
| `Dockerfile`, `scripts/build-image.sh` | `approval-gate`, `approval-pubkey`, `migrations/`만 든 이미지. 사용자 65532, 셸 없음 |
| `charts/bot-approval` | Deployment, Service, NetworkPolicy, 설정 파일, 승인 문서 볼륨. 값의 형식은 `values.schema.json` |
| `scripts/package-chart.sh` | 이미지 다이제스트를 차트의 기본값에 적어 묶음 |
| `.github/workflows/image.yml` | PR과 `main`에서는 만들어 검사만 함. 발행은 `main`에서 직접 실행할 때만(`workflow_dispatch`) |

```sh
sh scripts/build-image.sh dev arm64 --load -t bot-approval:dev # 이 기기의 아키텍처로
tests/image.sh # 이미지 안의 게이트로 제안, 승인, 승인 문서 발급까지
tests/chart.sh # 렌더링과 설정 검사. helm, yq가 필요함
```

- 발행하면 이미지는 `ghcr.io/ai-workkit/bot-approval:git-<커밋 12자>`, 차트는 `oci://ghcr.io/ai-workkit/charts/bot-approval`의 `0.1.0-git-<커밋 12자>`다. 차트 하나가 같은 커밋의 이미지와 마이그레이션을 가리킨다
- 이미지에 시스템 인증서가 없다. 온톨로지와 DB의 CA는 Secret으로 준다. 인증서가 필요한 `https` 수집기는 쓸 수 없다
- 차트는 마이그레이션을 돌리지 않는다. `bot-deploy`의 마이그레이션 Job이 이미지의 `/migrations`를 읽는다
- 비밀값은 Secret의 이름과 키만 받는다. DB 비밀번호는 `PGPASSWORD`로 주므로 접속 문자열에 넣지 않는다
- 볼륨의 폴더는 다른 사용자도 읽을 수 있어 게이트가 거부한다. init 컨테이너가 `approval-gate prepare-outbox`로 그 안에 `documents`를 0700으로 만든다. 문서를 읽는 쪽은 같은 사용자(65532)로 돌아야 한다
- 승인 문서 볼륨을 파드 하나만 써서 레플리카는 1이다. 새 판은 앞 파드를 내린 뒤 뜬다

## IP 차단

`ipblock.New`가 `block_ip` 핸들러를 만든다.

- 2인 승인이 필요하다
- 사설·예약·너무 넓은 대역과 허용 목록 대역은 실행 직전에 거절한다
- 차단 항목에는 만료를 반드시 넣는다
- 만료 상한은 24시간이다. `ai-workkit/ontology`의 `actions/block_ip.yaml`에 있는 `ttl` 상한(86400초)과 같다. `MaxTTL`로 더 낮출 수 있고 24시간을 넘기면 `ipblock.New`가 실패한다
- `TestMaxTTL_MatchesDefinition`이 상한과 정의 사본(`ipblock/testdata/block_ip.yaml`)의 `ttl` 상한을 대조한다. CI는 `ai-workkit/ontology` main의 정의로도 대조하고 값이 다르거나 정의를 받지 못하면 실패한다
- 사본은 `ai-workkit/ontology` 커밋 `bad483ed693ee09c0846a1deaf65b0d1320f8bd9`의 파일이다. 상한이 바뀌면 `maxTTL`, 사본, 이 커밋을 함께 바꾼다
- `ipblock.Run`을 직접 불러도 TTL이 0 이하이거나 24시간을 넘으면 목록에 넣지 않고 오류를 돌려준다
- 넣은 뒤 `Blocklist.List`로 다시 읽어 확인한다(readback)
- 같은 대역에 만료가 요청보다 늦은 항목이 있으면 확인 실패다. 다른 승인으로 들어간 차단일 수 있어 기존 항목의 만료는 줄이지 않는다
- 확인에 실패하면 `ErrReadbackMismatch`로 실패 처리하고 게이트는 성공으로 기록하지 않는다
- 실제 장치는 `ipblock.Blocklist` 구현으로 붙인다
- 파일 구현(`ipblock.FileBlocklist`)은 테스트와 로컬용이다

```go
h, err := ipblock.New(ipblock.Config{
	List: &ipblock.FileBlocklist{Path: "blocklist.json"}, TTL: 24 * time.Hour,
	Approvers: isLead,
})
gate.Register("block_ip", h)
```

## Slack 버튼 콜백

`slackcb.NewHandler`가 Slack 버튼(block_actions) 콜백을 받는다.

- 콜백은 신뢰하지 않는 입력이라 아래 순서로 거른다
- 핸들러는 게이트를 호출하지 않는다. 3초 안에 200을 응답하고 `Job`을 큐에 넣는다
- 작업자(`slackcb.Worker`)가 큐에서 꺼내 `Gate.ApproveCard`·`Gate.Reject`를 호출한다

1. 서명 검증: `X-Slack-Signature`(HMAC-SHA256, `v0:<시각>:<원본 본문>`)를 상수 시간으로 비교. `X-Slack-Request-Timestamp`가 5분 넘게 어긋나면 거부. 응답은 401, 본문 없이 상태 코드만
2. 형식 검사: 본문 64KiB 제한, 버튼 하나. 규약 밖 `action_id`·값 길이는 400으로 거부
3. 사용자 확인: `Config.Users`가 Slack 사용자를 게이트의 사람 ID로 변환. 모르는 사용자는 403. 제안의 `RequestedBy`와 같은 ID 체계여야 자기 승인 금지가 동작한다
4. 중복 제거: `api_app_id/팀/사용자/action_id/action_ts`를 키로 한 번만 큐에 넣는다. 큐가 가득 차면 키를 지우고 503을 응답해 Slack 재시도가 다시 처리되게 한다

버튼 규약:

- `action_id`: `approval.approve` 또는 `approval.reject`
- `value`: `<카드 해시 64자>:<제안 ID 1~128바이트>`. 해시가 없는 옛 형식은 400
- 이유를 고르는 메뉴(`static_select`)의 `action_id`도 `approval.reject`다. 고른 값은 `selected_option.value`에 `<이유 코드>:<버튼의 value>`로 온다
- 카드는 이 저장소가 보내지 않는다. `bot-runtime` 게시기가 접수 응답의 `message`를 올린다

## 승인 카드

`card.New`가 `signature.Card`를 Slack Block Kit 메시지로 만든다. 네트워크를 쓰지 않는다.

- 동작 영역은 액션 정의와 `params`에서 만들고, 봇이 쓴 `reason`은 「신뢰 안 됨」 아래에 줄마다 `│ `를 붙여 둔다
- 모든 글은 `plain_text`이고 보이지 않는 글자는 `\u{16진}`으로 보인다
- Slack 상한(블록 50개, 글 합계 40000바이트)을 넘으면 `card.ErrTooLarge`다. 줄이거나 생략하지 않는다
- 화면 문구나 배치를 바꾸면 `signature`에 새 템플릿 번호를 만든다. `TestNew_GoldenTemplate1`, `TestNew_GoldenTemplate2`가 두 템플릿을 고정한다. 둘은 거절하는 자리만 다르다
- 카드 해시를 제안에 저장하고, 클릭과 서명 직전에 대조한다. 예는 [docs/approval-v2.md](docs/approval-v2.md) 「승인 카드」

`MemDeduper`:

- 프로세스 메모리에만 키를 둔다. 재시작하면 키가 사라진다
- 같은 클릭이 다시 와도 게이트가 `ErrDuplicateClick`·`ErrAlreadyExecuted`로 막는다
- 이 경로에는 변경 실행 권한이 없다. 실행은 게이트의 핸들러만 한다

## 실행 기록

`botrecord.New`가 만든 기록기를 `Gate.WithRecorder`로 달면 사건마다 `bot-record`의 `record.Run`을 OTel span으로 남긴다.

- 모든 span은 제안을 만든 봇 실행의 trace(`Proposal.TraceParent`) 아래에 붙어 승인 한 건의 경과가 trace 하나로 보인다
- 기록기가 있으면 `Propose`가 `TraceParent` 없는 제안을 거부한다. 기록기가 없으면 기존대로 받는다
- 기록 실패는 승인·실행 결과를 바꾸지 않는다. `Config.Errors` 콜백으로만 알린다(nil이면 `New` 오류)
- 기록기 호출은 게이트 잠금 밖에서 한다
- `callog` 호출 기록은 남기지 않는다. 승인 경과는 제안한 봇의 trace에 붙으므로 이 봇은 하루 대사의 봇 단위가 아니다
- `TracerProvider`는 호출자가 만들어 넘긴다(`otelrecord.NewProvider`)

| 사건(`bot.event`) | 언제 | `bot.approval_status` | 그 밖 |
|---|---|---|---|
| `proposed` | `Propose` 성공 | `pending` | `bot.trigger=bot`, `bot.requested_by`, `bot.proposal_recorded_at` |
| `approval` | 승인 기록(수 모자람, 실행 직전 포함) | `pending` | `bot.approved_by`, `bot.role_at_decision` |
| `executed` | 선점 뒤 `Check`·`Run` 성공 | `approved` | `bot.approved_by` |
| `signed` | 선점 뒤 승인 문서 서명 성공(`WithIssuer`) | `approved` | `bot.approved_by` |
| `failed` | 선점 뒤 `Check`, `Run` 또는 서명 실패 | `approved` | `bot.execution_status=failure`, `bot.category=run_failed`, `invalid_arguments` 또는 `sign_failed` |
| `rejected` | `Reject` 성공 | `rejected` | `bot.role_at_decision` |
| `refused` | 게이트 검사 거부 | 만료면 `expired`, 그 밖 `pending` | `bot.category=refused`, `bot.refusal=<코드>` |

- `bot.requested_by`(`bot:<id>`)는 제안한 봇, `bot.proposal_recorded_at`(RFC 3339, UTC)은 온톨로지가 제안을 기록한 때다. `bot-record`의 하루 대사가 온톨로지의 제안 수와 같은 봇, 같은 날로 세는 데 쓴다. 접수한 시각은 기록한 때보다 늦어 자정을 넘을 수 있다
- 제안자가 사람이면 `bot.requested_by`를 남기지 않는다. 사람은 전처럼 `bot.on_behalf_of`에만 있다. 온톨로지가 `recorded_at`을 주지 않으면 `bot.proposal_recorded_at`만 빠지고 접수는 된다
- 두 값은 기록에만 쓴다. 자기 승인 검사, 접수한 제안의 내용 해시, 카드, 승인 문서에는 들어가지 않는다
- 정책 승인의 사건은 `bot.trigger=bot`이고 `bot.approved_by`가 `policy:`로 시작한다
- `bot.role_at_decision`은 `Handler.Roles`가 확인한 역할이다. `Approvers`만 쓰는 핸들러의 사건에는 없다
- 없는 제안에 대한 클릭은 붙일 trace가 없어 기록하지 않는다
- 거부는 `bot.execution_status=success`다. 게이트가 정해진 대로 거부한 정상 처리이고 거부 수는 `bot.refusal`로 센다
- 거부 코드: `self_approval`, `not_allowed`, `owner_unknown`, `sha_mismatch`, `duplicate_click`, `already_executed`, `rejected`, `card_mismatch`, `role_unavailable`, `sign_rule_refused`, `sign_check_unavailable`, `other`. 오류 문구에는 SHA 같은 값이 섞이므로 코드만 남긴다
- `approval`과 `executed`·`failed`는 한 번의 클릭에서 이 순서로 두 건이 나온다
- span 이름은 `bot.run bot-approval`이다

```go
rec, err := botrecord.New(botrecord.Config{
	Tracer: tp.Tracer("bot-approval"), Version: version,
	Errors: func(err error) { log.Print(err) },
})
gate := approval.New(store, nil).WithRecorder(rec)
```

## 승인 문서 서명

`signature.Signer`가 승인 수가 찬 제안에 ed25519로 서명한 승인 문서(봉투) v2를 낸다(`ai-workkit/bot-approval#12`). `bot-guard`와 같은 형식이고, 필드 규칙·발급·검증·키 교체는 [docs/approval-v2.md](docs/approval-v2.md)에 적는다.

- 봉투: `{"v":2,"key_id":...,"payload":<base64url 무패딩>,"sig":<base64url 무패딩 64바이트>}`, 16384바이트 이하
- 서명 대상: `"ai-workkit/approval/v2\0"` + payload 바이트 그대로
- payload 필드 15개: 제안 필드와 승인자·시각·nonce·traceparent에 `action_type_version`, `params`, `attachments`, `card_template`, `card_sha256`
- v1 문서는 발급하지도 받지도 않는다

게이트 연결:

```go
signer, err := signature.New(signature.Config{
	KeyID: "bot-approval-2027-01", Seed: seed, MaxTTL: 24 * time.Hour,
	Action:  actionSource, // 제안에 고정된 액션 유형 버전·파라미터·첨부. nil이면 발급 실패
	Actions: defs,         // signature.NewActionDefs로 만든 액션 유형 정의
})
gate := approval.New(store, nil).WithIssuer(signer)
// 제안 접수 전에 signer.Card(p)의 해시를 p.CardSHA256에 넣는다. 발급기가 있으면 없는 제안을 거부한다
res, err := gate.ApproveCard(ctx, id, approver, currentSHA, cardSHA256) // 승인 수가 찬 클릭에서만 res.Envelope가 채워진다
```

- `WithIssuer`를 달면 승인 수가 찬 제안에서 핸들러 `Run`을 부르지 않고 서명한 문서를 `Result.Envelope`로 돌려준다. 실행은 문서를 검증하는 `bot-guard`가 한다
- 실행 직전 인자 검사(`Check`)는 서명 전에 그대로 한다. 실패하면 서명하지 않는다
- 거절·만료·SHA 불일치·자기 승인·승인 수 부족은 기존 게이트가 먼저 거부한다. `Signer.Issue`도 거절됨·처리됨·만료·승인 수 부족 상태를 따로 거부한다
- 서명은 선점 한 번에 한 번만 나간다. 문서를 잃어도 다시 발급하지 않고 새 제안을 만든다. 서명 실패도 같다(`approval.ErrSignFailed`, 기록기 `bot.category=sign_failed`)
- 서명 성공 사건은 `signed`(`bot.approval_status=approved`)로 기록한다

서명 키:

- 시드(32바이트)는 파일(`signature.SeedFromFile`, 권한 0600이 아니면 거부)이나 환경 변수(`signature.SeedFromEnv`)로 받는다. 형식은 16진 64자 또는 base64url 무패딩 43자
- 키 값은 로그·오류 문구·`%v` 출력에 넣지 않는다. 키 보관 위치는 `ai-workkit/bot-guard#9` 결정을 따른다
- 키 생성·저장 코드는 없다

공개 키 배포:

```sh
go run ./cmd/approval-pubkey -key-id bot-approval-2027-01 -seed-file /path/to/seed
```

```toml
[[approval.keys]]
id = "bot-approval-2027-01"
public_key = "<base64url 무패딩 32바이트>"
```

- 출력 조각을 `bot-guard`의 `guard.toml` `[approval]` 아래에 붙인다. `-seed-env <변수 이름>`도 된다
- 키 교체 절차는 [docs/approval-v2.md](docs/approval-v2.md) 「키 교체」
- 프로그램에서는 `Signer.PublicKey()`·`Signer.GuardConfigKey()`

테스트 벡터:

- `signature/testdata/vectors.json`은 `ai-workkit/bot-guard` 커밋 `f094ae42a511390b9c3e1a2ca864363baf82dffd`의 `testdata/approval/v2/vectors.json` 사본이다. SHA-256 `defef158a0fc4987427eeceb2471f77af6153cac650ea49b9fe1272310d0e3f5`
- 원본이 바뀌면 사본과 위 출처, SHA-256을 함께 바꾼다
- `TestVectors_ByteForByte`는 같은 payload에서 봉투가 바이트까지 같은지, `TestVectors_VerifyCodes`는 검증 결과 코드가, `TestVectors_CardCanonical`은 카드 정규 표현과 해시가 같은지 본다
- 테스트 키는 RFC 8032 7.1 TEST 1 공개 시험 키다. 실제 키가 아니다

## 검증

```sh
gofmt -l .
go vet -tags integration ./...
golangci-lint run --build-tags=integration
go test -race -tags integration ./...
tests/migrations.sh
sh scripts/pins.sh --check
curl -fsSL -o /tmp/block_ip.yaml https://raw.githubusercontent.com/ai-workkit/ontology/main/actions/block_ip.yaml
BLOCK_IP_DEFINITION=/tmp/block_ip.yaml go test -count=1 ./ipblock
```

- `integration` 태그 테스트는 Docker로 `postgres:18` 컨테이너를 띄우고 끝나면 지운다. Docker가 없으면 실패한다
- `tests/migrations.sh`는 커밋을 고정한 `bot-migrate`로 `migrations/`를 적용해 파일 검사와 확장·축소 순서를 확인한다. `docker`, `go`, `openssl`이 필요하다
