# approval-gate HTTP 인터페이스

부르는 쪽이 볼 문서. 실행 방법과 설정 키는 [README.md](../README.md) 「approval-gate 실행」, 결정의 이유는 [design/gate-service.md](design/gate-service.md) 「#21 승인 게이트 서비스」.

| 호출자 | 경로 | 하는 일 |
|---|---|---|
| `ontology` | `POST /v1/proposals` | 제안 접수 |
| `runtime` | `POST /v1/interactions` | 승인·거절 버튼 전달 |
| `runtime` | `GET /v1/approvals/<제안 ID>/envelope` | 게시기가 실행하는 액션의 승인 문서 읽기. `APPROVAL_ENVELOPE_API=true`일 때만 있음 |
| 없음(인증 없음) | `GET /healthz`, `GET /readyz` | 살아 있는지, 저장소를 읽는지 |

`approval-gate`가 부르는 것(호출자 `approval`): 온톨로지의 제안 API `GET /v1/proposals/<ID>`, 이슈 조회 API `GET /v1/issues/<Issue 객체 ID>`, 역할 확인 API `POST /v1/authz/role-check`, 서명 직전 확인 API `GET /v1/proposals/<ID>/sign-check`, 결정 기록 API `POST /v1/proposals/<ID>/decisions`.

## 요청 서명

Go에서는 `reqauth.Sign(request, body, caller, key, time.Now())`.

- 머리글: `X-Ai-Workkit-Caller`, `X-Ai-Workkit-Timestamp`(Unix 초), `X-Ai-Workkit-Signature`(`v1=<소문자 16진 64자>`). 각각 정확히 한 번
- 서명 대상: `"ai-workkit/request/v1\0"` + 호출자 + `\n` + 시각 + `\n` + 메서드 + `\n` + 요청 URI(경로와 질의) + `\n` + 본문 바이트
- 알고리즘: HMAC-SHA256. 키는 32바이트(16진 64자), 호출자마다 하나나 둘(둘은 교체 기간)
- 시각은 서버 시각의 앞뒤 300초까지
- 300초 안의 재전송은 막지 않음. 접수는 같은 결과를 돌려주고, 클릭은 `duplicate_click`이나 `already_executed`로 끝남
- `runtime` 키를 가진 쪽은 아무 Slack 사용자의 클릭을 만들 수 있음. 관문만 갖고 모델을 부르는 워커에는 주지 않음. 승인 문서를 읽는 데도 같은 키를 쓰므로 문서도 관문이 읽어 넘김
- `APPROVAL_SHOW_EVIDENCE=true`면 `runtime` 키를 가진 쪽은 기다리는 제안의 근거 값도 볼 수 있음. 그 제안을 승인할 수 있는 사람에게 보이는 만큼까지

고정값: 키 `0b` 32번 반복, 호출자 `ontology`, 시각 `1800000000`, `POST /v1/proposals`, 본문 `{"proposal_id":"prop-0001"}`

```sh
printf 'ai-workkit/request/v1\0ontology\n1800000000\nPOST\n/v1/proposals\n{"proposal_id":"prop-0001"}' |
  openssl dgst -sha256 -mac HMAC -macopt hexkey:$(printf '0b%.0s' $(seq 32))
```

```text
v1=c8263598c62697c16545eac665caa2de01bf087e1475f011314644d0122b812e
```

## 공통 응답

- `application/json`. 오류 본문은 `{"code":"<코드>"}`뿐
- 표에 없는 경로와 메서드는 Go 표준 라우터의 404·405(글 본문)

| 상태 | `code` | 조건 |
|---|---|---|
| 400 | `bad_request` | 본문 형식 오류. 접수 요청의 모르는 필드, 중복 키, ID 형식 위반 |
| 401 | `unauthorized` | 서명 확인 실패. 어느 검사인지 구분하지 않음 |
| 403 | `wrong_caller` | 다른 호출자의 경로 |
| 413 | `too_large` | 본문 상한 초과 |

## POST /v1/proposals

- 본문 4KiB 이하: `{"proposal_id":"prop-0001"}`
- ID는 `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`
- 제안이 원본에 커밋된 뒤에 부름

201(새 접수)과 200(같은 제안을 다시 접수)의 본문은 같다. `message`는 Slack 메시지 본문(`text`, `blocks`)이고 게시기가 그대로 올린다. `APPROVAL_REJECT_REASONS=true`면 마지막 블록의 거절하는 요소가 `static_select`다. 모르는 필드를 거부하는 쪽은 켜기 전에 이 저장소의 `card` 패키지를 올려야 한다.

```json
{"proposal_id":"prop-0001","card_sha256":"<64자>","message":{"text":"승인 요청: create_issue","blocks":[]}}
```

| 상태 | `code` | 조건 |
|---|---|---|
| 404 | `unknown_proposal` | 원본에 없음 |
| 409 | `proposal_conflict` | 같은 ID가 있는데 내용이나 카드가 다름, 이미 선점·거절됨, 기한 지남 |
| 422 | `invalid_proposal` | 원본 응답의 필드 누락·형식, 요청자 규칙 위반, `traceparent` 없음, 카드를 만들 수 없는 인자 |
| 422 | `unknown_action` | 켜진 액션의 정의에 `(action, version)`이 없음 |
| 422 | `bound_sha_unsupported` | `bound_sha`가 있는데 규칙 파일에 `sign_check`가 없거나 정의의 `bind_sha`가 `none`임 |
| 422 | `card_too_large`, `expired` | 카드가 Slack 상한을 넘음, 기한 지남 |
| 503 | `proposal_unavailable`, `store_unavailable` | 원본이나 DB 오류. 다시 부르면 됨 |

## POST /v1/interactions

- 본문 256KiB 이하: Slack `block_actions` payload JSON 그대로(Socket Mode 메시지의 `payload` 값). 고치지 않고 넘김
- 거절 이유를 고르는 메뉴의 클릭도 같음. `action_id`는 `approval.reject`이고 값은 `actions[0].selected_option.value`의 `<이유 코드>:<버튼의 value>`. 모르는 코드는 400 `bad_request`
- 요청 안에서 끝까지 처리함. 부른 쪽이 먼저 끊어도 서명과 전달은 마치고, 결과는 다시 보낸 요청의 `refused`로 알 수 있음

200의 본문:

```json
{"outcome":"recorded","code":"","approvals":1,"required":2}
```

| 상태 | `outcome` | `code` | 뜻 |
|---|---|---|---|
| 200 | `recorded` | | 승인을 기록함. 수가 모자람 |
| 200 | `signed` | | 승인 문서를 발급하고 전달함. 게시기가 실행하는 액션이면 저장함 |
| 200 | `rejected` | | 거절함. `approvals`, `required`는 0 |
| 200 | `refused` | `self_approval`, `not_allowed`, `owner_unknown`, `duplicate_click`, `already_executed`, `rejected`, `card_mismatch`, `sha_mismatch`, `sign_rule_refused`, `expired`, `other` | 게이트가 거부함. `owner_unknown`은 이슈 대상의 소유 팀이 설정에 없거나 온톨로지에 이슈가 없어 아무도 승인·거절할 수 없음 |
| 200 | `failed` | `sign_failed`, `delivery_failed` | 제안이 처리됨으로 끝남. 새 제안이 필요함 |
| 200 | `confirm` | | 승인하지 않고 근거를 보임. 아래 「승인 전에 보이는 근거」 |
| 200 | `confirm` | `evidence_changed` | 앞에서 본 뒤 근거가 바뀌어 승인하지 않고 다시 보임 |
| 403 | | `wrong_app` | `api_app_id`가 승인 앱과 다름 |
| 403 | | `unknown_user` | 사용자 파일에 없는 `<팀 ID>/<사용자 ID>` |
| 404 | | `unknown_proposal` | 접수하지 않은 제안 |
| 409 | | `proposal_changed` | 원본 내용이 접수 때와 다름 |
| 503 | | `proposal_unavailable`, `role_unavailable`, `store_unavailable` | 판단하지 못함. 다시 누르면 됨. 커밋 응답만 잃은 경우의 다음 클릭은 `already_executed`이고 새 제안이 필요함 |
| 503 | | `sign_check_unavailable` | 지금 커밋이나 서명 단계 규칙을 확인하지 못했거나, 확인이 늦어 서명할 시간이 모자라 승인하지 않음. 다시 누르면 됨 |
| 503 | | `evidence_unavailable` | 근거를 읽지 못해 승인하지 않음. 다시 누르면 됨 |

- `confirm`과 `evidence_unavailable`은 `APPROVAL_SHOW_EVIDENCE=true`일 때만 나옴
- 온톨로지가 거절, 실패, 실행을 기록한 제안은 원본이 404를 돌려주므로 그 뒤의 클릭은 `refused`가 아니라 503 `proposal_unavailable`

### 승인 전에 보이는 근거

`APPROVAL_SHOW_EVIDENCE=true`면 카드의 승인 버튼은 승인하지 않고 근거를 보여 준다. 그 글의 승인 버튼을 눌러야 승인된다. 거절 버튼은 전과 같다.

```json
{"outcome":"confirm","code":"","approvals":0,"required":2,"ephemeral_message":{"text":"승인 전 근거 확인","blocks":[]}}
```

`ephemeral_message`에는 누른 사람이 볼 수 있는 근거의 값이 들어 있다. 받은 쪽이 지킬 것:

- 클릭 payload의 `response_url`에 `response_type: ephemeral`, `replace_original: false`를 붙여 보냄. 방이나 스레드에 올리지 않음. 방에 있는 다른 사람은 그 값을 볼 권한이 없을 수 있음
- DB와 로그에 남기지 않음
- 고치지 않고 보냄. 버튼의 `action_id`는 카드와 같은 `approval.approve`이고 그 클릭도 이 경로로 넘김
- 이 글을 보내지 못하면 누른 사람에게 오류를 보임. 승인되지 않은 상태이고 카드의 버튼을 다시 누르면 됨
- 보낼 수 있게 된 뒤에 켬. 모르는 `outcome`으로 버리면 아무도 승인할 수 없음

버튼의 값은 `evidence:<근거 해시>:<카드 버튼 값>`이고 최대 267바이트. 해시에는 누른 사람, 카드, 제안, 받은 근거 전체가 들어 있다. 누를 때 근거를 다시 읽어 해시가 같아야 승인으로 넘어간다.

## GET /v1/approvals/<제안 ID>/envelope

정의의 `executor`가 `publisher`인 액션의 승인 문서를 읽는다. `APPROVAL_ENVELOPE_API=true`가 아니면 경로가 없다(글 본문의 404).

- 본문 없음. 서명 대상의 본문은 빈 바이트. 본문이 있으면 413
- 200의 본문은 봉투 바이트 그대로([approval-v2.md](approval-v2.md)). 읽어도 상태가 바뀌지 않으므로 응답을 잃으면 다시 읽음
- 받은 쪽은 `signature.Verifier`로 검증하고 nonce를 한 번만 받아야 함. 이 API는 같은 문서를 여러 번 내줌

| 상태 | `code` | 뜻 | 다시 부르기 |
|---|---|---|---|
| 400 | `bad_request` | ID 형식 위반 | 안 함 |
| 404 | `unknown_proposal` | 접수하지 않은 제안 | 안 함 |
| 409 | `not_signed` | 서명 전, 거절됨, 서명 실패. 어느 쪽인지는 온톨로지의 제안 상태로 봄 | 상태가 `pending`이면 기한까지 |
| 410 | `expired` | 제안이나 문서의 기한이 지남 | 안 함 |
| 404 | `no_envelope` | 서명했지만 내줄 문서가 없음. `bot-guard`가 실행하는 액션이거나 저장된 문서가 검사를 통과하지 못함 | 안 함 |
| 503 | `store_unavailable` | DB 오류 | 함 |

- 저장된 문서도 내주기 전에 서명, 기한, 제안 ID, 지금 정의의 `executor`를 다시 확인함
- 문서를 저장한 뒤 `signed` 응답만 잃었거나 저장의 커밋 응답을 잃은 경우에도 문서는 읽힘. 클릭 응답이 `sign_failed`여도 결정 기록이 `signed`면 문서가 있음
- 문서에는 `reason`과 인자가 들어 있음. 로그에 남기지 않음

## 제안 API 응답 형식

`approval-gate`가 `ontology` 쪽에 요청하는 형식. 온톨로지의 `GET /v1/proposals/{id}`가 이 절을 따른다.

```json
{"proposal_id":"prop-0001","action_type":"create_issue","action_type_version":"0123456789abcdef",
 "target":"ai-workkit/bot-guard","params":{"tracker":"github","container":"ai-workkit/bot-guard","title":"느린 엔드포인트","labels":["p1"]},"attachments":[],
 "reason":"p95 3초","bound_sha":"","requested_by":"bot:ops-board","on_behalf_of":"person:alice",
 "expires_at":1800003600,"traceparent":"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
 "recorded_at":1800000000}
```

- `recorded_at`을 뺀 열두 필드는 모두 필수, `null`과 중복 키 거부, 모르는 필드는 무시
- `recorded_at`은 온톨로지가 제안을 기록한 때(Unix 초). `proposed` 사건의 `bot.proposal_recorded_at`에만 씀. 없거나 `null`이면 그 속성만 빼고 접수함. 정수가 아니면 `invalid_proposal`
- `expires_at`은 Unix 초, 응답 본문 256KiB 이하, 리다이렉트는 따라가지 않음
- `create_issue`의 `target`은 `params.container`와, `close_issue`의 `target`은 `params.issue`와 같아야 함. 다르면 클릭이 `owner_unknown`으로 거부됨
- 없는 제안은 404. 다시 시도하지 않음(요청 시간 제한 2초)
- 요청자 규칙: `bot:`과 `person:` `on_behalf_of`면 그 사람, `bot:`이고 빈 값이면 봇, `person:`이고 빈 값이나 같은 값이면 그 사람. 그 밖은 `invalid_proposal`. 봇인 `requested_by`는 따로 `proposed` 사건의 `bot.requested_by`에 남김

### 근거

`APPROVAL_SHOW_EVIDENCE=true`면 승인 버튼을 누를 때 `GET /v1/proposals/<ID>?viewer=person:<id>`로 읽는다. `viewer`는 클릭 payload의 `user.id`를 사용자 파일에서 바꾼 사람이다. 형식의 원본은 `ai-workkit/ontology`의 `api/openapi.yaml`이고 규칙은 그 저장소의 `docs/design/proposals.md` 「승인자가 보는 근거」다.

```json
{"proposal_id":"prop-0001","evidence":[
 {"state":"changed","type":"Alert","id":"alert:1","observed_at":"2026-12-31T00:05:00Z","stale":false,
  "changed":["severity"],"omitted":[],"now":{"severity":"page"},"then":{"severity":"low"}},
 {"state":"unavailable","stale":null,"changed":[],"omitted":[]}]}
```

- 이 요청에서는 `proposal_id`와 `evidence`만 읽음
- `evidence`가 없으면 `evidence_unavailable`. `viewer`를 모르는 판의 온톨로지를 근거 없는 제안으로 읽지 않음
- `state`, `stale`, `changed`, `omitted`는 필수. `unavailable`이 아니면 `type`, `id`, `observed_at`도 필수. 모르는 `state`와 서로 어긋난 값도 `evidence_unavailable`
- 다시 시도하지 않음(요청 시간 제한 1.5초, 본문 256KiB 이하, 리다이렉트는 따라가지 않음)
- 접수와 서명에는 `viewer`를 붙이지 않음

## 이슈 조회 API 응답 형식

`close_issue`를 누를 때 소유 팀을 찾으려고 한 번 읽는다. 주소와 키는 제안 API와 같다. 온톨로지의 `GET /v1/issues/{id}`가 이 절을 따른다.

`GET /v1/issues/issue:I_kwDOexample`

```json
{"id":"issue:I_kwDOexample","tracker":"github","key":"ai-workkit/bot-guard#1","repo":"ai-workkit/bot-guard","stale":false}
```

- 다섯 필드 모두 필수, `null`과 중복 키 거부, 모르는 필드는 무시. `id`는 요청한 값과 같아야 함
- `tracker`, `key`는 `Issue` 객체의 속성. `repo`는 `issue_in`이 가리키는 `Repo`의 `full_name`이고 링크가 없으면(Jira 포함) 빈 글자
- `stale`은 신선도 목표를 넘겼는지. 참이면 `role_unavailable`로 거부함. 다른 저장소나 프로젝트로 옮긴 이슈를 옛 소유 팀이 승인하는 일을 막음
- 없거나 지워졌거나 `approval`이 볼 수 없는 이슈는 404. 클릭은 `owner_unknown`으로 거부됨
- 404가 아닌 오류와 형식 오류는 `role_unavailable`. 다시 시도하지 않음(요청 시간 제한 2초, 본문 256KiB 이하, 리다이렉트는 따라가지 않음)
- ID는 `^issue:[A-Za-z0-9_=-]+$`. 다르면 부르지 않고 `owner_unknown`

## 역할 확인 API

클릭한 사람이 승인하거나 거절할 수 있는지 클릭마다 묻는다. 주소와 키는 제안 API와 같다. 형식의 원본은 `ai-workkit/ontology`의 `api/openapi.yaml`이다.

`POST /v1/authz/role-check`

```json
{"subject":"person:alice","roles":["member"],"team":"team:devex"}
```

- `subject`는 사용자 파일이 정한 사람, `roles`는 액션 정의의 `approver_roles`, `team`은 `role_scope`가 `target_owner`일 때 대상의 소유 팀이고 아니면 빈 글자
- 본문까지 서명함(`approval` 호출자)

```json
{"allowed":true,"role":"member"}
```

- 200이고 `allowed`가 참이며 `role`이 물어본 `roles`에 있을 때만 승인·거절을 받음
- 200이고 `allowed`가 거짓, `role`이 빈 글자면 `not_allowed`
- 그 밖은 모두 `role_unavailable`: 무응답, 200이 아닌 상태(404 포함), 빠진 필드, `null`, 중복 키, 두 필드가 어긋난 응답
- 다시 시도하지 않음(요청 시간 제한 2초, 본문 256KiB 이하, 리다이렉트는 따라가지 않음). 답을 캐시하지 않음

## 서명 직전 확인 API

규칙 파일에 `sign_check`를 적은 액션을 승인할 때 클릭마다, 정책 승인 액션은 접수할 때마다 묻는다. 거절, 근거를 보이기만 하는 클릭, 이미 승인한 사람의 클릭에는 묻지 않는다. 주소와 키는 제안 API와 같다. 온톨로지 쪽 설명은 그 저장소의 `docs/design/proposals.md` 「서명 직전 확인」이다.

`GET /v1/proposals/prop-0001/sign-check`

```json
{"proposal_id":"prop-0001","action_type_version":"0123456789abcdef","checked":["repo_allowed"],"refused":"",
 "current_sha":"0123456789abcdef0123456789abcdef01234567","stale":false}
```

- 온톨로지는 물을 때마다 그 제안의 정의에서 `stages`에 `sign`이 있는 규칙을 모두 다시 돌리고 대상의 지금 커밋을 읽음. 기록한 제안의 커밋(`bound_sha`)을 돌려주면 안 됨
- 여섯 필드 모두 필수, `null`과 중복 키 거부, 모르는 필드는 무시. `proposal_id`는 요청한 값과 같아야 함
- `action_type_version`은 판정에 쓴 정의의 버전. 승인자가 본 카드의 버전과 다르면 쓰지 않음
- `checked`는 돌린 규칙의 ID. 게이트가 고정한 정의의 `sign` 단계 규칙이 모두 있어야 함
- `refused`는 어긋난 규칙의 ID이고 없으면 빈 글자. `validation:`을 붙이지 않음. 거부하면 뒤의 규칙은 돌리지 않아도 됨
- `current_sha`는 대상의 지금 커밋. 정의의 `bind_sha`가 `none`이면 빈 글자
- `stale`은 규칙이나 커밋을 읽은 객체가 신선도 목표를 넘겼는지
- `refused`가 있으면 `sign_rule_refused`, 커밋이 다르면 `sha_mismatch`. 그 밖에 통과가 아닌 것은 모두 `sign_check_unavailable`(무응답, 404를 포함해 200이 아닌 상태, `stale`이 참, 형식 오류). 정책 승인의 접수에서는 어긋난 규칙과 다른 커밋이 `invalid_proposal`, 나머지가 `proposal_unavailable`
- 다시 시도하지 않음(요청 시간 제한 2초, 본문 256KiB 이하, 리다이렉트는 따라가지 않음). 답을 캐시하지 않음

## 결정 기록 API

`APPROVAL_SEND_DECISIONS=true`일 때 결정 하나마다 한 번 보낸다. 주소와 키는 제안 API와 같다. 형식의 원본은 `ai-workkit/ontology`의 `api/openapi.yaml`이고 규칙은 그 저장소의 `docs/design/proposals.md` 「승인 기록」이다.

`POST /v1/proposals/prop-0001/decisions`

```json
{"kind":"approval","actor":"person:alice","role":"member","at":1800000000}
```

| `kind` | 때 | 함께 보내는 값 |
|---|---|---|
| `approval` | 승인을 기록함 | `actor`, `role`. 정책 승인이면 `actor`(`policy:<액션>@<버전>`)만 |
| `rejected` | 거절을 기록함 | `actor`, `role`. 카드에서 이유를 골랐으면 `refusal`(`wrong_target`, `weak_evidence`, `already_done`, `not_needed`, `bad_timing`, `other`) |
| `signed` | 승인 문서에 서명함 | 없음 |
| `failed` | 서명이나 전달에 실패함 | `refusal`(`sign_failed`, `delivery_failed`) |

- `at`은 DB에 결정을 적은 시각(Unix 초). 다시 보내도 같은 값
- 200이고 본문에 `status`가 있어야 기록한 것으로 봄
- 다시 보내지 않는 답: 400 `bad_request`, 404 `unknown_proposal`, 409 `proposal_closed`, 413 `too_large`. 상태와 코드가 모두 맞아야 함. 이 API가 없는 판의 온톨로지나 프록시의 404로 결정을 버리지 않으려는 것
- 이유를 적은 `rejected`에 `bad_request`가 오면 `refusal`을 빼고 한 번 더 보냄. `rejected`의 `refusal`을 모르는 판의 온톨로지도 거절은 기록함. 이유를 남기려면 온톨로지를 먼저 배포한 뒤 `APPROVAL_REJECT_REASONS`를 켬
- 그 밖은 다시 보냄(요청 시간 제한 2초, 리다이렉트는 따라가지 않음)
- 거부한 클릭, 접수, 만료는 보내지 않음

## 승인 문서 전달

정의의 `executor`가 `guard`인 액션만 폴더로 전달한다. `publisher`인 액션의 문서는 폴더에 쓰지 않고 위 「GET /v1/approvals/<제안 ID>/envelope」로 내준다.

- `APPROVAL_OUTBOX_DIR`에 `<제안 ID의 SHA-256 16진>.json`, 권한 0600. 내용은 봉투 바이트 그대로([approval-v2.md](approval-v2.md))
- 임시 파일(`.tmp-*`)에 다 쓴 뒤 이름을 바꿈. 읽는 쪽은 `*.json`만 읽음
- 읽는 쪽은 실행 저장소에 선점을 남긴 뒤 지움. 두 프로세스는 같은 UID로 같은 서버에서 돎
- 전달에 실패하면 문서를 다시 만들지 않음
