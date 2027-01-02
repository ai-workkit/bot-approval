# 승인 상태 저장소와 승인 게이트 서비스 계약

- 이슈: #22(제안 내용 저장 제거와 Postgres 저장소 보강), #21(승인 게이트 서비스 실행 파일과 설정)
- 구현 순서: #22 → #21. #21은 #22가 만든 `approval.NewJoinedStore`, `approval.ProposalSource`를 씀
- 기준 코드: main 14f6387
- 그대로 두는 계약: `docs/design/tasks/ba-v2.md`, `docs/design/tasks/ba-v2x.md`의 승인 문서 v2 형식, 카드 정규 표현, 서명 벡터. `signature` 패키지와 `signature/testdata/vectors.json`은 고치지 않음
- 바꾸는 계약: `ba-v2x.md` 「`approval` 패키지」의 저장소 표. SQLite와 Postgres 구현이 상태만 담게 됨
- 같이 읽을 것: `ai-workkit/ontology` `docs/decisions/0003-온톨로지-서비스.md`, `ai-workkit/bot-runtime` `docs/decisions/0002-공용-런타임.md`, `ai-workkit/bot-deploy` `docs/decisions/0006-사내-로컬-동일-배포.md`

## 목표

- bot-approval DB에는 승인 상태와 1회 실행 표시만 둠. 제안 내용의 원본은 온톨로지 제안 기록 하나
- 접수한 뒤 원본의 내용이 바뀌면 그 제안은 승인되지 않음
- 커밋이 오류로 끝난 승인은 실행도 서명도 하지 않음을 시험으로 고정
- 게이트, 저장소, 카드, 서명을 조립한 실행 파일 `approval-gate` 하나로 제안 접수부터 승인 문서 발급까지 돎

## 범위 밖

| 일 | 맡는 곳 |
|---|---|
| 온톨로지 제안 API 서버와 접수 호출 | `ontology#31` |
| Slack Socket Mode 수신과 승인 버튼 전달 | `bot-runtime#33` |
| 액션 정의 파일에서 승인 조건 읽기, `bound_sha` 다시 읽기, 서명 직전 검증 규칙 | #13 |
| 클릭 시점 역할을 온톨로지 권한 API로 확인, `role_at_decision` 기록 | #14 |
| 정책 승인 직전의 규칙 실행과 커밋 읽기 | #13, #15 |
| 카드와 처리 결과를 Slack에 올리는 일 | `bot-runtime#28`의 게시기 |
| 승인 문서를 받아 실행하는 `bot-guard exec` | `bot-guard`(명령을 만드는 이슈 없음) |
| 서비스 역할 `GRANT` | `bot-deploy#24` |
| 마이그레이션 적용 Job | `bot-deploy#23` |

## 두 이슈가 함께 쓰는 것

```text
온톨로지 ──(제안 ID)──▶ approval-gate ──(내용 읽기)──▶ 온톨로지 제안 API
                          │  카드 생성, 상태 저장
관문 ──(버튼 payload)──▶ │  내용 해시·카드 해시·승인 규칙 확인, 선점, 서명
                          ▼
                    승인 문서 폴더 ──▶ bot-guard 실행기
```

| 타입 | 만드는 이슈 | 쓰는 곳 |
|---|---|---|
| `approval.State`, `approval.StateStore` | #22 | `pgstore`, `sqlitestore` |
| `approval.ProposalSource` | #22 | #21의 `internal/proposalapi`가 구현 |
| `approval.JoinedStore` | #22 | #21의 서비스가 게이트에 넣음 |
| `approval.ErrProposalUnavailable`, `approval.ErrProposalChanged` | #22 | #21이 응답 코드로 바꿈 |
| `storetest.Contents`, `storetest.Join` | #22 | 저장소 시험 전부 |

## #22 제안 내용 저장 제거와 저장소 보강

### DB에 남는 것과 빠지는 것

| 값 | 두는 곳 | 이유 |
|---|---|---|
| `action`, `target`, `reason`, `requested_by`, `bound_sha`, `trace_parent` | 온톨로지. 읽을 때마다 가져옴 | 제안 내용. 원본은 한 곳 |
| `content_sha256`(신규) | DB | 접수한 내용의 해시. 읽은 내용과 비교 |
| `card_sha256` | DB(그대로) | 승인자에게 보여 준 카드 |
| `required`, `expires_at` | DB(그대로) | 접수 때 게이트가 확정한 승인 조건. `required`는 선점과 같은 트랜잭션에서 읽어야 함 |
| 승인자, 거절, 선점, 결과 | DB(그대로) | bot-approval이 원본 |

- 해시를 두는 이유: 카드 해시는 동작, 대상, 인자, `reason`, `bound_sha`를 덮지만 요청자와 `trace_parent`는 덮지 않음. 요청자가 바뀌면 자기 승인 금지가 풀림
- 기한과 승인 수는 원본 값을 다시 읽지 않고 DB 값을 씀. 접수 뒤 원본에서 늘리거나 줄여도 영향 없음
- `run_err`에는 오류 문구가 남음. `Check`를 붙이는 쪽(#13)은 오류 문구에 제안의 값을 넣지 않음

### 공개 인터페이스

`approval/state.go`(신규):

```go
// State는 bot-approval이 원본인 승인 상태다. 제안 내용은 담지 않는다.
type State struct {
	ID            string
	Required      int
	ExpiresAt     time.Time
	CardSHA256    string
	ContentSHA256 string

	Approvers  []string // 승인한 순서
	Rejected   bool
	RejectedBy string
	Claimed    bool
	Finished   bool
	RunErr     string
}

// StateStore는 상태만 보관한다. Create는 State의 앞 다섯 필드만 저장한다.
// 나머지 네 메서드의 규약은 Store와 같다.
type StateStore interface {
	Create(ctx context.Context, s State) error
	Get(ctx context.Context, id string) (State, error)
	AddApproval(ctx context.Context, id, approver string, at time.Time) (approvals int, claimed bool, err error)
	Reject(ctx context.Context, id, approver string, at time.Time) error
	Finish(ctx context.Context, id string, runErr error, at time.Time) error
}

// ProposalSource는 제안 내용의 원본이다. Required, ExpiresAt, CardSHA256은 쓰이지 않는다.
type ProposalSource interface {
	Proposal(ctx context.Context, id string) (Proposal, error)
}

// JoinedStore는 상태와 내용을 합쳐 Store로 보인다. StateStore를 품어 나머지 메서드를 그대로 넘긴다.
type JoinedStore struct{ /* 비공개 */ }
func NewJoinedStore(states StateStore, source ProposalSource) (*JoinedStore, error) // 하나라도 nil이면 오류

// ContentSHA256은 DB에 두지 않는 값의 해시다. UTF-8이 아닌 문자열이 있으면 오류다.
func (p Proposal) ContentSHA256() (string, error)

var (
	ErrProposalUnavailable = errors.New("제안 내용을 읽지 못함")
	ErrProposalChanged     = errors.New("제안 내용이 접수 때와 다름")
)
```

- `Gate`와 `Store` 인터페이스는 바꾸지 않음. `MemStore`는 제안을 통째로 담는 `Store`로 남고 단위 시험에만 씀
- `pgstore.Store`, `sqlitestore.Store`는 `StateStore` 구현으로 바뀜. `Open`, `Close`의 모양은 그대로
- `JoinedStore.Create`: `ContentSHA256`을 계산해 `StateStore.Create`. 계산 오류면 `ErrInvalidProposal`이고 저장하지 않음
- `JoinedStore.Get`: 상태 읽기 → `source.Proposal` → 해시 비교 → `Required`, `ExpiresAt`, `CardSHA256`을 상태 값으로 덮어써 `Record` 반환

### 내용 해시

- SHA-256(`"ai-workkit/approval-proposal\0"` + JSON 문자열 배열), 소문자 16진 64자
- 배열 순서: `[ID, Action, Target, Reason, RequestedBy, BoundSHA, TraceParent]`
- 직렬화는 `encoding/json/v2`의 `json.Marshal([]string{...})`. 공백 없음, HTML 문자를 이스케이프하지 않음, 잘못된 UTF-8은 오류
- 배열로 두는 이유: 이어 붙이면 `("ab","c")`와 `("a","bc")`가 같아짐

고정값(`TestContentSHA256_Golden`):

```text
["prop-0001","create_issue","ai-workkit/bot-guard","느린 엔드포인트 <b>","person:alice","","00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"]
25da9b922193b073564657e3dfb2d2bb8176021cf8455d7e9f0b846bcb121d4c
```

### 마이그레이션

`migrations/0003_approval_content_hash.sql`:

```sql
-- 제안 내용의 원본은 온톨로지다. 접수한 내용의 해시만 남긴다. 빈 값인 옛 제안은 승인되지 않는다.
ALTER TABLE approval_proposals
    ADD COLUMN content_sha256 text NOT NULL DEFAULT '',
    ALTER COLUMN action DROP NOT NULL,
    ALTER COLUMN target DROP NOT NULL,
    ALTER COLUMN reason DROP NOT NULL,
    ALTER COLUMN requested_by DROP NOT NULL,
    ALTER COLUMN bound_sha DROP NOT NULL,
    ALTER COLUMN trace_parent DROP NOT NULL;
```

`migrations/0004_drop_proposal_content.sql`: 같은 여섯 열을 `DROP COLUMN`. 첫 SQL 앞에 `-- bot-migrate: contract after=0003`을 적음(#37)

- 파일을 나누는 이유: `bot-deploy#23`이 확장 뒤 축소 순서를 요구함. 0003만 적용된 DB에서도 새 코드가 돎
- 0003과 0004를 같은 배포에 넣어도 됨. 이 표에 쓰는 실행 파일이 아직 나간 적이 없음. #21이 배포된 뒤의 열 삭제는 한 판을 건너서 함
- `bot-migrate`는 처음 배포하는 DB에만 0003과 0004를 함께 적용함. 앞 배포의 기록이 있으면 0003이 그 기록에 있어야 0004를 적용함. `tests/migrations.sh`가 확인함(#37)
- `pgstore.Open`의 확인 질의는 `content_sha256`을 읽음. 0003이 빠진 DB면 시작하지 않음
- 옛 행은 `content_sha256`이 비어 있어 클릭이 `ErrProposalChanged`로 끝남. 새 제안을 만듦
- Postgres의 `DROP COLUMN`은 값을 바로 지우지 않음. 기존 행이 갱신되거나 표를 다시 쓸 때 사라짐. 운영 데이터가 없는 지금은 추가 작업이 없음

SQLite는 스키마 판 3(#14에서 판 4, #13에서 판 5).

- 새 파일: 여섯 열이 없고 `content_sha256 TEXT NOT NULL DEFAULT ''`이 있는 표
- 판 2 파일: `Open`의 같은 트랜잭션에서 열 추가, 여섯 열 `DROP COLUMN`, 판 3. 판 1 파일은 판 2를 거쳐 판 3까지 한 번에 올림
- 판 3 파일은 옛 코드가 `모르는 스키마 판`으로 거부함

`migrations/0005_approval_role.sql`(#14): `approval_approvers`에 `role_at_decision text NOT NULL DEFAULT ''`

- 열을 더하기만 하므로 옛 코드도 그대로 돎. 앞선 승인은 빈 값
- `pgstore.Open`의 확인 질의가 이 열도 읽음. 0005가 빠진 DB면 시작하지 않음
- 서비스 역할 권한은 그대로. `approval_approvers`의 `INSERT`는 표 전체에 주어짐. 거절의 역할을 DB에 두려면 `approval_proposals`의 열 단위 `UPDATE`를 넓혀야 해 실행 기록에만 남김
- SQLite는 스키마 판 4. 판 1~3 파일은 `Open`에서 한 번에 올림

`migrations/0006_approval_decisions.sql`(#13): `approval_proposals`에 `rejected_role`, `delivery_failed_at`, `decisions_done`, `decision_refusal`

- 열을 더하기만 하므로 옛 코드도 그대로 돎. `pgstore.Open`의 확인 질의가 `decisions_done`을 읽어 0006이 빠진 DB면 시작하지 않음
- 거절의 역할은 온톨로지가 필수로 받으므로 DB에 둠. 위 #14의 결정을 바꾼 것
- 열 단위 `UPDATE` 권한이 늘어남(아래 「서비스 역할 권한」). 0006을 적용한 뒤, 새 실행 파일이 뜨기 전에 줘야 함
- SQLite는 스키마 판 5

`migrations/0007_approval_envelopes.sql`(#52): 게시기가 읽을 승인 문서의 테이블 `approval_envelopes(proposal_id, envelope)`

- 상태 테이블에 열을 더하지 않고 따로 둠. 제안 내용이 든 값이 상태 행에 섞이지 않고, 지우는 권한을 이 테이블에만 줌. `UPDATE` 권한은 필요 없음
- `pgstore.Open`은 이 테이블을 보지 않음. `APPROVAL_ENVELOPE_API=true`일 때만 `PrepareEnvelopes`가 테이블과 권한 셋을 확인하고 모자라면 시작하지 않음. 켜지 않은 배포는 0007과 새 권한 없이도 돎
- SQLite는 켤 때 테이블을 만들고 스키마 판은 5 그대로. 기존 테이블이 바뀌지 않아 옛 실행 파일로 되돌려도 파일이 열림

`migrations/0008_approval_reject_reason.sql`: `approval_proposals`에 `rejected_reason text NOT NULL DEFAULT ''`

- 열을 더하기만 하므로 옛 코드도 그대로 돎. 앞선 거절은 빈 값. `pgstore.Open`의 확인 질의가 이 열을 읽어 0008이 빠진 DB면 시작하지 않음
- 이유가 있을 때만 이 열을 고침. 새 권한 없이도 끈 채로 돌고 이유 없는 거절이 됨. `APPROVAL_REJECT_REASONS=true`면 시작할 때 `PrepareRejectReasons`가 권한을 봄. 클릭이 온 뒤에 알면 거절까지 실패함
- SQLite는 스키마 판 6

### 거절 이유

| 정한 것 | 까닭 |
|---|---|
| 거절 버튼을 `static_select`로 바꾸고 고르는 순간 거절 | 클릭 한 번만 늘어남. 관문은 `view_submission`을 받지 않아 모달은 쓸 수 없음. 거절한 뒤 따로 물으면 답하지 않은 거절은 이유가 비고, 이미 보낸 결정을 고쳐야 함 |
| `action_id`는 그대로 `approval.reject` | 관문이 `action_id`로 나누고 본문을 그대로 넘겨 고칠 것이 없음 |
| 새 템플릿 번호 2. 1도 계속 만들고 받음 | 화면이 바뀌면 번호를 바꾼다는 규칙. 승인 상태에는 해시만 있어 `Card.Shown`이 번호마다 견줘 찾음. 새 열이 필요 없고 설정을 바꿔도 올라간 카드가 깨지지 않음 |
| 기본은 끔 | `bot-guard`는 템플릿 1만 받고, `bot-runtime`은 카드에 모르는 필드가 있으면 올리지 않음. 두 저장소가 먼저 바뀌어야 함 |
| 온톨로지가 이유를 거부하면 빼고 다시 보냄 | `bad_request`는 다시 보내지 않는 답이라 그대로 두면 거절 기록이 없어지고 제안이 `pending`으로 남음 |
| 실행 기록은 `bot.refusal` | 거부 코드의 형식과 같은 snake_case. `rejected`와 `refused`는 `bot.event`로 구분함. bot-record의 새 키가 필요 없음 |

### 서비스 역할 권한

`bot-deploy#24`에 넘기는 값. 이 저장소에서는 부여하지 않음.

| 표 | 권한 |
|---|---|
| `approval_proposals` | `SELECT`, `INSERT`, `UPDATE (rejected_by, rejected_role, rejected_at, claimed_at, finished_at, run_err, delivery_failed_at, decisions_done, decision_refusal)`. `APPROVAL_REJECT_REASONS=true`일 때만 `UPDATE (rejected_reason)`도 |
| `approval_approvers` | `SELECT`, `INSERT` |
| `approval_envelopes`(#52) | `SELECT`, `INSERT`, `DELETE`. `APPROVAL_ENVELOPE_API=true`일 때만 |

- `approval_envelopes`의 권한은 0006의 열 권한과 다른 배포로 줌. `bot-migrate`는 권한 SQL이 가리키는 테이블이 없으면 배포를 멈추므로, 함께 넣으면 0007이 없는 이미지를 배포할 수 없게 됨. 순서: 이 저장소의 0007이 든 이미지 → `bot-deploy`의 권한 SQL → `APPROVAL_ENVELOPE_API=true`
- `UPDATE`를 열로 좁히면 서비스 역할이 `required`, `expires_at`, 두 해시를 고치지 못함. `TestServiceRole_DocumentedGrants`가 이 권한만으로 저장소가 도는지 봄. `FOR UPDATE`는 열 하나의 `UPDATE` 권한이면 됨

### 오류와 실패 때 동작

| 상황 | 결과 | 승인 상태 |
|---|---|---|
| 원본을 읽지 못함(시간 초과, 5xx, 원본에 없음) | `ErrProposalUnavailable`(원인을 `%w`로 감쌈) | 그대로. 나중에 다시 누르면 이어짐 |
| 원본 내용의 해시가 다름, 저장한 해시가 빈 값 | `ErrProposalChanged` | 그대로. 새 제안을 만듦 |
| 상태 행이 없음 | `ErrUnknownProposal` | 원본을 읽지 않음 |
| `AddApproval`의 커밋이 거부됨 | `claimed=false`와 오류. 실행과 서명 없음 | 되돌아감. 다시 누를 수 있음 |
| 커밋됐지만 응답을 잃음 | 같음 | 선점이 남음. 다음 클릭은 `ErrAlreadyExecuted`이고 새 제안을 만듦 |
| 선점 뒤 원본을 읽지 못함 | `ErrSignFailed` | 처리됨으로 끝남. 다시 서명하지 않음 |

- 앞의 두 오류는 `Gate`가 `refused` 사건을 남기지 않음. 믿을 수 있는 제안 내용과 `trace_parent`가 없어서임. #21의 서비스 로그에 코드가 남음
- 거절 버튼도 원본을 읽어야 처리됨. 원본이 멈춘 동안에는 승인도 되지 않으므로 제안은 기한이 지나 끝남

### 커밋 실패 주입 방법

`approval/pgstore/pgstore_test.go`에 둠. 시제품에서 두 방법 모두 동작을 확인함.

- 커밋 거부: `approval_approvers`의 `INSERT`에 `DEFERRABLE INITIALLY DEFERRED` 제약 트리거를 걸고 함수에서 `RAISE EXCEPTION`. 삽입은 성공하고 `COMMIT`이 오류로 끝남
- 응답 유실: `pgxpool.Config.ConnConfig.DialFunc`이 `net.Conn`을 감쌈. `Write`에 `commit\x00`이 보이면, 다음 `Read`에서 서버 응답을 받은 뒤 연결을 닫고 `io.ErrUnexpectedEOF`를 돌려줌. 풀은 `pgxpool.NewWithConfig`로 만들어 `&Store{pool: pool}`에 넣음

### 파일별 변경

| 파일 | 변경 |
|---|---|
| `approval/state.go`(신규) | 위 인터페이스 |
| `approval/state_test.go`(신규) | 패키지 `approval_test`. 아래 단위 시험 |
| `approval/pgstore/pgstore.go` | `StateStore` 구현, `Create`·`Get`의 열, `Open`의 확인 질의 |
| `approval/pgstore/pgstore_test.go` | `storetest.Join`으로 게이트를 만들도록 고침, 커밋 실패와 스키마 시험 추가 |
| `approval/sqlitestore/sqlitestore.go` | 스키마 판 3, 판 올리기, `Create`·`Get`의 열 |
| `approval/sqlitestore/sqlitestore_test.go` | 같은 도우미 변경, 판 올리기 시험 |
| `approval/storetest/contents.go`(신규) | `Contents`(메모리 원본), `Join` |
| `migrations/0003_approval_content_hash.sql`(신규) | 열 추가, `NOT NULL` 해제 |
| `migrations/0004_drop_proposal_content.sql`(신규) | 여섯 열 삭제 |
| `README.md` | 「저장소」 절. 담는 값, 연결 예(`NewJoinedStore`), 마이그레이션 파일, 서비스 역할 권한 |

`approval/storetest/contents.go`:

```go
type Contents struct{ /* 비공개 */ }                 // 메모리 제안 원본. ProposalSource 구현
func NewContents() *Contents
func (c *Contents) Put(p approval.Proposal)          // 같은 ID면 덮어씀
func Join(t *testing.T, s approval.StateStore, c *Contents) approval.Store // Create가 c에 없는 제안을 넣고 이어서 저장
```

- `storetest.Run`의 단언은 고치지 않음. 두 저장소는 `Join`을 거쳐 지금과 같은 규약 시험을 통과함
- `AGENTS.md`의 검증 순서에 `-tags integration`을 넣는 일은 이슈에서 사람 몫. 구현 PR에서 고치지 않음
- 의존성 추가 없음

### 안전장치별 테스트

안전장치를 빼면 적힌 테스트가 실패해야 함.

| 안전장치 | 빼는 방법 | 실패해야 하는 테스트 |
|---|---|---|
| 커밋 오류 때 실행 금지(저장소) | `pgstore.inTx`가 커밋 오류를 버림 | `TestCommitRejected_NotRun`, `TestCommitReplyLost_NotRun` |
| 커밋 오류 때 실행 금지(반환값) | `AddApproval`이 오류와 함께 `claimed=true`를 돌려줌 | `TestCommitRejected_ReportsNotClaimed` |
| 저장소 오류 때 실행·서명 금지(게이트) | `ApproveCard`가 `AddApproval`의 오류를 무시하고 `claimed`만 봄 | `TestApproveCard_StoreErrorRunsNothing` |
| 접수 뒤 바뀐 내용 거부 | `JoinedStore.Get`의 해시 비교 삭제 | `TestJoinedStore_RefusesChangedContent` |
| 접수 뒤 바뀐 내용 거부 | 해시에서 필드 하나를 뺌 | `TestJoinedStore_RefusesChangedContent/<필드>`, `TestContentSHA256_Golden` |
| 원본 무응답 때 승인 거부 | `source.Proposal`의 오류를 무시하고 상태만으로 `Record`를 만듦 | `TestJoinedStore_SourceDownRefuses` |
| 확정한 승인 조건 유지 | `Required`, `ExpiresAt`, `CardSHA256`을 원본 값으로 둠 | `TestJoinedStore_KeepsStoredConditions` |
| 제안 내용을 DB에 두지 않음 | 0004를 빼거나 내용 열을 더함 | `TestSchema_StateColumnsOnly`, `TestStore_KeepsNoContent` |
| 마이그레이션이 빠진 DB 거부 | `Open`의 확인 질의에서 `content_sha256`을 뺌 | `TestOpen_WithoutContentHash` |
| 역할을 적지 못하는 DB 거부(#14) | `Open`의 확인 질의에서 `role_at_decision`을 뺌 | `TestOpen_WithoutRoleColumn` |
| 결정의 순서와 셈(#13) | `FinishDecision`의 앞 번호 조건을 뺌, 오류 뒤에도 다음 결정을 보냄 | `TestDecisionContract/finish_decision_counts_in_order`, `TestDecisions_OutageKeepsApprovalAndOrder` |
| 재시작 뒤 이어 보내기(#13) | 시작할 때 보내지 않음 | `TestDecisionSender_RetriesOnTickAndWake`, `TestDecisions_ResumeAfterRestart`, `TestBinary_SendsDecisionsAfterRestart` |
| 영구 거부의 구분(#13) | 상태만 봄 | `TestDecide_RefusedOrRetry` |
| 클릭 시점 역할 저장(#14) | `AddApproval`에 빈 역할을 넘김 | `TestApprove_RoleCheckerDecides`, `TestStoreContract/approve_keeps_role` |
| 옛 행의 승인 거부 | 빈 해시를 통과시킴 | `TestMigrations_OldRowIsRefused`(Postgres), `TestOpen_UpgradesVersion2`(SQLite) |

테스트 내용:

- `TestApproveCard_StoreErrorRunsNothing`: `AddApproval`이 `(1, true, 오류)`를 돌려주는 가짜 저장소. 핸들러를 쓰는 게이트에서는 `Run` 0회, 발급기를 단 게이트에서는 `Issue` 0회. Docker 없이 돎
- `TestCommitRejected_NotRun`: 트리거를 건 뒤 승인하면 오류이고 `Run` 0회. 트리거를 지우고 같은 사람이 다시 누르면 `Run` 1회
- `TestCommitRejected_ReportsNotClaimed`: 같은 트리거에서 `AddApproval`을 직접 부르면 오류와 `claimed=false`
- `TestCommitReplyLost_NotRun`: 승인은 오류, `Run` 0회. 새 연결로 읽은 상태는 `Claimed=true`, `Finished=false`. 다른 사람의 다음 클릭은 `ErrAlreadyExecuted`이고 `Run`은 그대로 0회
- `TestJoinedStore_RefusesChangedContent`: 일곱 필드를 하나씩 바꾼 표. 게이트 클릭이 `ErrProposalChanged`이고 승인자 0명, `Run` 0회
- `TestJoinedStore_KeepsStoredConditions`: 접수 뒤 원본의 `Required`를 2에서 1로, 기한을 하루 뒤로, 카드 해시를 다른 값으로 바꿈. 첫 승인에서 실행되지 않고, 원래 기한이 지나면 `ErrExpired`
- `TestSchema_StateColumnsOnly`: `information_schema.columns`(SQLite는 `PRAGMA table_info`)의 열 집합이 정확히 `id`, `expires_at`, `required`, `created_at`, `rejected_by`, `rejected_at`, `claimed_at`, `finished_at`, `run_err`, `card_sha256`, `content_sha256`(#13에서 0006의 네 열을 더함)
- `TestStore_KeepsNoContent`: 여섯 필드에 서로 다른 표시 문자열을 넣어 접수, 승인, 결과 기록까지 마친 뒤 두 표의 행을 글자로 읽어 표시가 0건. SQLite는 DB 파일과 `-wal` 바이트에서 찾음
- 재시작·풀 둘·겹치는 요청 시험은 지금 이름과 단언을 그대로 둠

### 이슈 완료 조건과 대응

| 조건 | 테스트 |
|---|---|
| bot-approval 표에 제안 내용 열이 없음 | `TestSchema_StateColumnsOnly` |
| 커밋 오류 때 핸들러가 호출되지 않음 | `TestCommitRejected_NotRun`, `TestCommitReplyLost_NotRun`, `TestApproveCard_StoreErrorRunsNothing` |

### 검증 명령

```sh
test -z "$(gofmt -l .)" && go vet -tags integration ./... && golangci-lint run --build-tags=integration
go test -race ./...
go test -race -tags integration ./...
git diff --exit-code origin/main -- signature
```

- 기대 결과: 모두 종료 코드 0, 건너뛴 테스트 없음
- `integration` 시험은 Docker와 `postgres:18` 이미지가 필요하고 CI에서도 돎

### 남는 것

- 온톨로지 제안 API에서 실제로 읽기. `ontology#31`이 열려 있어 여기서는 `ProposalSource`와 메모리 구현으로 시험함. HTTP 구현은 #21
- `AGENTS.md` 검증 순서 변경(사람)
- 위 두 가지가 남으므로 구현 PR은 `Refs #22`로 엶

## #21 승인 게이트 서비스

### 결정

| 항목 | 결정 | 이유 |
|---|---|---|
| 실행 파일 | `cmd/approval-gate` 하나. 제안과 버튼을 HTTP로 받음 | 부르는 쪽이 다른 저장소의 프로세스 둘 |
| 제안 접수 | 요청에는 제안 ID만. 내용은 제안 API에서 읽음 | 내용이 두 길로 들어오면 어느 쪽이 맞는지 판단해야 함. 접수 요청을 위조해도 원본에 있는 제안만 등록됨 |
| 버튼 처리 | 요청 안에서 끝까지 처리하고 결과를 응답 | 메모리 큐에 넣고 200을 주면 재시작 때 클릭이 조용히 사라짐 |
| 요청 인증 | 호출자별 공유 키의 HMAC-SHA256 서명 | 아래 「요청 인증」 |
| 저장소 | `sqlite`(로컬), `postgres`(운영) 중 하나를 반드시 지정 | 기본값이 있으면 운영에서 SQLite로 뜰 수 있음 |
| 승인 문서 전달 | `Delivery` 인터페이스. 첫 구현은 폴더에 파일 쓰기 | `bot-guard`에 문서를 받는 API가 없음 |
| 설정 | 환경 변수. 비밀값은 파일 경로나 환경 변수 이름으로 받음 | `bot-deploy` ADR-0006이 세 배포 대상의 환경 변수 키를 같게 둠 |

- `slackcb.NewHandler`(Slack 서명을 직접 확인하는 입구)는 이 서비스에서 열지 않음. ADR-0002가 수신을 관문의 Socket Mode로 정함. 코드는 그대로 둠
- `slackcb.Worker.Handle`은 요청 처리에서 바로 부름. `Loop`, `Job` 큐, `Deduper`는 쓰지 않음. 같은 클릭이 다시 와도 게이트가 `duplicate_click`, `already_executed`로 거부함

### 요청 인증

Socket Mode 메시지에는 확인할 Slack 서명이 없음. Slack 문서는 인증된 WebSocket으로 받으므로 메시지마다 검증할 필요가 없다고 적음. 그래서 관문이 넘긴 요청은 관문의 신원으로 믿을 수밖에 없고, 호출자를 확인하는 방법이 따로 필요함.

| 방법 | 판단 |
|---|---|
| 호출자별 HMAC 서명(채택) | 쿠버네티스, Compose, 맥에서 같은 설정. 키가 요청에 실리지 않고 본문까지 덮음 |
| 고정 토큰 | 요청마다 토큰이 실려 로그나 프록시에 남으면 그대로 쓸 수 있음 |
| 쿠버네티스 서비스 계정 토큰 | Compose 대상에 없음 |
| mTLS | 세 대상에서 클라이언트 인증서 발급과 교체가 필요. 나중에 HMAC 위에 더할 수 있음 |

서명 규칙:

- 머리글: `X-Ai-Workkit-Caller`, `X-Ai-Workkit-Timestamp`(Unix 초), `X-Ai-Workkit-Signature`(`v1=<소문자 16진 64자>`). 각각 정확히 한 번
- 서명 대상: `"ai-workkit/request/v1\0"` + 호출자 + `\n` + 시각 + `\n` + 메서드 + `\n` + 요청 URI(경로와 질의) + `\n` + 본문 바이트
- 키는 32바이트(16진 64자). 호출자마다 하나나 둘. 둘은 교체 기간에 씀
- 시각은 앞뒤 300초까지. 비교는 `hmac.Equal`
- 호출자마다 부를 수 있는 경로가 하나. `ontology`는 제안 접수, `runtime`은 버튼 전달
- 300초 안의 재전송은 막지 않음. 접수는 같은 결과를 돌려주고, 클릭은 `duplicate_click`이나 `already_executed`로 끝남

고정값(`TestSign_Golden`): 키 `0b` 32번 반복, 호출자 `ontology`, 시각 `1800000000`, `POST /v1/proposals`, 본문 `{"proposal_id":"prop-0001"}`

```text
v1=c8263598c62697c16545eac665caa2de01bf087e1475f011314644d0122b812e
```

키가 새면 생기는 일:

| 키 | 할 수 있는 일 |
|---|---|
| `ontology` | 원본에 있는 제안의 접수. 카드에 보이는 내용은 바꾸지 못함 |
| `runtime` | 아무 Slack 사용자의 클릭을 꾸며 낼 수 있음. 승인 수를 혼자 채울 수 있음 |

- `runtime` 키는 관문만 갖고 모델을 부르는 워커에는 주지 않음. 유출이 의심되면 두 번째 키를 넣고 첫 키를 지운 뒤 재시작

`reqauth` 패키지(공개. `bot-runtime`과 `ontology`가 가져다 씀):

```go
const (
	HeaderCaller    = "X-Ai-Workkit-Caller"
	HeaderTimestamp = "X-Ai-Workkit-Timestamp"
	HeaderSignature = "X-Ai-Workkit-Signature"
	Domain          = "ai-workkit/request/v1\x00"
	MaxSkew         = 5 * time.Minute
)

var ErrUnauthorized = errors.New("요청 인증 실패") // 어느 검사에서 걸렸는지 구분하지 않는다

type Key struct{ /* 비공개. String, GoString, LogValue가 값을 가림 */ }
func ParseKey(s string) (Key, error)                 // 앞뒤 공백 제거 뒤 16진 64자. 오류에 값을 넣지 않음

func Sign(r *http.Request, body []byte, caller string, k Key, now time.Time)
func Verify(keys map[string][]Key, r *http.Request, body []byte, now time.Time) (caller string, err error)
```

### HTTP 인터페이스

공통:

- 응답은 `application/json`. 오류 본문은 `{"code":"<코드>"}`뿐이고 오류 문구를 싣지 않음
- 응답은 필드 순서가 정해진 구조체로 씀. `map`을 `encoding/json/v2`로 쓰면 키 순서가 매번 다름
- 인증 실패 401 `unauthorized`, 다른 호출자의 경로 403 `wrong_caller`, 본문 상한 초과 413 `too_large`, 형식 오류 400 `bad_request`
- 요청 본문은 `encoding/json/v2`로 읽음. 접수 요청은 모르는 필드와 중복 키를 거부

#### `POST /v1/proposals`

- 호출자 `ontology`, 본문 4KiB 이하: `{"proposal_id":"prop-0001"}`
- 제안 ID는 `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`. 승인 문서보다 좁힘. ID가 제안 API의 경로에 들어가므로 `/`와 `..`를 막음
- 호출은 제안이 원본에 커밋된 뒤에 함

처리 순서:

1. `ProposalSource.Proposal`로 내용 읽기
2. `bound_sha`가 비어 있지 않으면 거부. 클릭 시점의 커밋을 다시 읽는 코드가 #13에 있어, 받아도 승인될 수 없음
3. `Signer.Card` → `card.New`. `View.Required`는 규칙 파일의 `min_approvals`이고 정의의 `approvals`보다 적을 수 없음. 기한은 정의의 `expires_in`까지로 줄임
4. `CardSHA256`을 채워 `Gate.Propose`
5. 201과 아래 본문. `message`는 `card.Message` 그대로이고 게시기가 Slack에 올림

```json
{"proposal_id":"prop-0001","card_sha256":"<64자>","message":{"text":"승인 요청: create_issue","blocks":[]}}
```

- 같은 ID가 다시 오면 `Store.Get`으로 확인. 대기 중이고 카드 해시가 같으면 200과 같은 본문. 응답을 잃은 호출자가 다시 불러 카드를 받음

| 상태 | `code` | 조건 |
|---|---|---|
| 404 | `unknown_proposal` | 원본에 없음 |
| 409 | `proposal_conflict` | 같은 ID가 있는데 내용이나 카드가 다름, 이미 선점·거절됨, 기한 지남 |
| 422 | `invalid_proposal` | 원본 응답의 필드 누락·형식, 요청자 규칙 위반, `traceparent` 없음, 카드를 만들 수 없는 인자 |
| 422 | `unknown_action` | 켜진 액션의 정의에 `(action, version)`이 없음 |
| 422 | `bound_sha_unsupported` | `bound_sha`가 있음 |
| 422 | `card_too_large`, `expired` | `card.ErrTooLarge`, `approval.ErrExpired` |
| 503 | `proposal_unavailable`, `store_unavailable` | 원본이나 DB 오류. 다시 부르면 됨 |

#### `POST /v1/interactions`

- 호출자 `runtime`, 본문 256KiB 이하: Slack `block_actions` payload JSON 그대로. Socket Mode 메시지의 `payload` 값이고 관문은 고치지 않음
- 상한을 256KiB로 두는 이유: payload에 버튼이 달린 원래 메시지가 들어 있고, 카드 글만 40000바이트까지 나옴

처리 순서:

1. `slackcb.ParseInteraction`
2. `api_app_id`가 설정한 승인 앱과 다르면 403 `wrong_app`
3. `<팀 ID>/<사용자 ID>`를 사용자 파일에서 사람 ID로 바꿈. 없으면 403 `unknown_user`
4. `Worker.Handle`
5. `Result.Envelope`가 있으면 `Delivery.Deliver`. `Handle`이 결과 기록 오류를 함께 돌려줘도 전달함

```json
{"outcome":"recorded","code":"","approvals":1,"required":2}
```

| 상태 | `outcome` | `code` | 뜻 |
|---|---|---|---|
| 200 | `recorded` | | 승인을 기록함. 수가 모자람 |
| 200 | `signed` | | 승인 문서를 발급하고 전달함 |
| 200 | `rejected` | | 거절함 |
| 200 | `refused` | `approval.RefusalCode` | 게이트가 거부함 |
| 200 | `failed` | `sign_failed`, `delivery_failed` | 제안이 처리됨으로 끝남. 새 제안이 필요함 |
| 404 | | `unknown_proposal` | 접수하지 않은 제안 |
| 409 | | `proposal_changed` | `ErrProposalChanged` |
| 503 | | `proposal_unavailable`, `role_unavailable`, `store_unavailable` | 판단하지 못함. 다시 누르면 됨. 커밋 응답만 잃은 경우의 다음 클릭은 `already_executed`이고 새 제안이 필요함 |

- 처리 context는 요청에서 떼어 냄: `context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)`. 관문이 먼저 끊어도 선점한 제안의 서명과 전달을 마침
- Slack은 3초 안에 응답을 받아야 함. 관문이 기다리는 시간은 `bot-runtime#33`이 정하고, 그 전에 끊은 요청의 결과는 다시 보낸 요청의 `refused`로 알 수 있음

#### `GET /healthz`, `GET /readyz`

- 인증 없음. `healthz`는 늘 200
- `readyz`는 2초 안에 `StateStore.Get(ctx, "")`가 `ErrUnknownProposal`이면 200, 아니면 503. 원본 API는 보지 않음. 원본이 멈추면 모든 복제본이 함께 빠지기 때문

### 제안 API 클라이언트

`internal/proposalapi`:

```go
type Config struct {
	BaseURL string         // https. 루프백 주소만 http 허용
	Key     reqauth.Key    // 호출자 이름은 approval
	Roots   *x509.CertPool // nil이면 시스템 인증서
	Timeout time.Duration  // 0이면 2초
	Now     func() time.Time
}
func New(cfg Config) (*Client, error)
func (c *Client) Proposal(ctx context.Context, id string) (approval.Proposal, error)      // approval.ProposalSource
func (c *Client) Detail(rec approval.Record) (signature.ActionDetail, error)              // signature.ActionSource
```

요청: `GET <BaseURL>/v1/proposals/<ID>`, 빈 본문으로 `reqauth.Sign`. 200 응답:

```json
{"proposal_id":"prop-0001","action_type":"create_issue","action_type_version":"0123456789abcdef",
 "target":"ai-workkit/bot-guard","params":{"title":"느린 엔드포인트","labels":["p1"]},"attachments":[],
 "reason":"p95 3초","bound_sha":"","requested_by":"bot:ops-board","on_behalf_of":"person:alice",
 "expires_at":1800003600,"traceparent":"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}
```

- 이 형식은 `ontology#31`에 요청하는 값. 이름은 온톨로지 `Proposal` 객체의 속성을 따르고 `target`, `attachments`, `traceparent`를 더함. `ontology#31`이 다르게 정하면 이 패키지만 고침
- 열두 필드 모두 필수, `null` 거부, 중복 키 거부. 모르는 필드는 무시함. 원본이 `status` 같은 속성을 더해도 멈추지 않음
- `params`는 `signature.Params`, `attachments`는 `signature.Attachment`로 읽음. `expires_at`은 Unix 초
- 응답의 `proposal_id`가 요청한 ID와 다르면 `ErrInvalidProposal`
- 응답 본문 256KiB 상한. 리다이렉트를 따라가지 않음
- 404는 `approval.ErrUnknownProposal`, 형식 오류는 `approval.ErrInvalidProposal`, 그 밖은 상태 코드만 적은 오류. 응답 본문을 오류에 넣지 않음
- 다시 시도하지 않음. 마지막 승인 클릭 하나에 읽기가 3번(게이트 확인, 선점 뒤 확인, 인자)이고 `create_issue`는 소유 팀 확인까지 4번, `close_issue`는 이슈 조회까지 5번. 뒤의 두 번이 실패하면 새 제안이 필요함

요청자 규칙(`Proposal.RequestedBy`):

| `requested_by` | `on_behalf_of` | 결과 |
|---|---|---|
| `bot:<id>` | `person:<id>` | `on_behalf_of` |
| `bot:<id>` | 빈 값 | `requested_by` |
| `person:<id>` | 빈 값이나 같은 값 | `requested_by` |
| 그 밖 | | `ErrInvalidProposal` |

- 게이트는 요청자 하나만 비교함. 사람 둘이 섞인 제안을 받으면 둘 중 하나의 자기 승인을 놓치므로 거부

### 클릭한 사람의 역할 확인

`approval/roles.go`(신규):

```go
// RoleChecker는 클릭 시점에 approver가 이 제안을 승인하거나 거절할 수 있는지 판단하고, 판단에 쓴 역할을 돌려준다.
// 권한이 없으면 ErrNotAllowed, 판단하지 못하면 그 밖의 오류다.
type RoleChecker interface {
	CheckApprover(ctx context.Context, p Proposal, approver string) (role string, err error)
}

var ErrRoleUnavailable = errors.New("승인 역할을 확인하지 못함")

type Handler struct {
	// 기존 필드, 이어서
	Roles RoleChecker // 있으면 Approvers를 보지 않는다
}
```

- 게이트의 승인과 거절이 같은 함수로 판단함. `Roles`가 있으면 `CheckApprover`, 없으면 지금의 `Approvers`. 둘 다 없으면 `ErrNotAllowed`
- 이슈 대상의 소유 팀(#30): `create_issue`, `close_issue`는 대상의 소유 팀 안의 역할만 셈(`internal/service/owners.go`의 `definitionRoles`)
  - 찾는 순서는 `ai-workkit/ontology` `docs/design/domain-ontology.md` 「Issue의 소유 팀」. 값이 없으면 `ErrOwnerUnknown`(`ErrNotAllowed`를 감쌈, 코드 `owner_unknown`)
  - 인자는 `Signer.Card`로 다시 만든 카드에서 읽고 해시가 접수 때와 다르면 `ErrProposalChanged`. 그래서 이슈 액션의 클릭은 원본을 한 번 더 읽음
  - `close_issue`의 이슈는 `internal/proposalapi/issue.go`가 읽음(#35). 온톨로지 API는 질의와 제안을 함께 맡는 서비스 하나라 제안 API의 주소와 키를 그대로 씀. 형식은 `docs/gate-api.md` 「이슈 조회 API 응답 형식」이고 `ontology#27`에 요청하는 값
  - 소유 팀을 볼지는 정의의 `role_scope`가 정함(#13). `target_owner`인데 소유 팀을 찾는 방법이 없는 액션은 `ErrOwnerUnknown`
- `ErrNotAllowed`가 아닌 오류는 `ErrRoleUnavailable`로 감싸 거부하고 `refused` 사건을 남김
- 이 서비스의 구현은 `definitionRoles`(#14). 정의의 `approver_roles`와 소유 팀을 `RoleSource`에 넘기고, `RoleSource`는 온톨로지의 `POST /v1/authz/role-check`를 부르는 `internal/proposalapi/role.go`. 형식은 `docs/gate-api.md` 「역할 확인 API」
  - 답을 캐시하지 않음. 무응답, 200이 아닌 상태, 어긋난 응답은 `ErrRoleUnavailable`
  - 돌려받은 역할은 `approval_approvers.role_at_decision`과 `approval`·`rejected` 사건의 `Role`에 남김
- `approval.RefusalCode(err error) string`(신규, `approval/event.go`): `botrecord`의 코드 표를 옮기고 `role_unavailable`, `expired`를 더함. `botrecord`는 이 함수를 부르고 지금 남기는 값은 그대로

### 서명 직전 확인 (#13)

`approval.Handler.Recheck`와 `internal/service/signcheck.go`. 기본은 끔이고 규칙 파일에서 액션마다 켬.

| 항목 | 결정 | 이유 |
|---|---|---|
| 묻는 곳 | 온톨로지의 새 API | GitHub 읽기 토큰을 쥔 프로세스를 늘리지 않음. `sign` 규칙도 온톨로지 저장소를 읽어야 함 |
| 시점 | 승인을 더하기 직전, 클릭마다 | 선점한 뒤에 확인하면 온톨로지가 잠깐 멈춘 것만으로 제안이 실패로 끝남. 앞선 승인자도 이미 바뀐 대상을 승인하지 않음 |
| 게이트 안의 자리 | 기한, 카드, 자기 승인, 역할, 중복 다음 | 거부할 클릭이 온톨로지를 부르지 않음. 거부가 `refused` 사건으로 남음. 확인 결과가 `duplicate_click`을 가리지 않음. 겹친 클릭은 `AddApproval`이 다시 거름 |
| 근거를 보이는 클릭 | 확인하지 않음 | 승인하지 않는 클릭임. 1.5초 안에 호출이 둘 더 들어가 온톨로지가 느리면 근거를 보지 못하고 승인도 못 함. 규칙에 어긋난 제안도 근거는 보이고, 누르면 거부됨 |
| 확인한 뒤 | 제안의 기한과 클릭의 남은 시간을 다시 봄 | 확인이 늦으면 선점한 뒤에 서명하지 못하고 제안이 끝남 |
| 남겨 둘 시간 | 5초. 클릭의 기한 10초는 그대로 | 선점한 뒤의 읽기가 둘이고 하나에 2초까지임. 온톨로지의 호출 하나가 1초쯤을 계속 넘기면 켠 액션은 승인되지 않음 |
| 요청 로그 | `sign_rule`에 어긋난 규칙의 ID | 고정한 정의에 있는 이름만 남김. 정의에 없는 ID는 온톨로지가 준 글자라 남기지 않음 |
| 확인과 서명 사이에 바뀐 커밋 | 게이트는 잡지 않음 | 문서에 `bound_sha`가 들어 있어 실행하는 쪽이 실행 직전에 지금 커밋과 견줌. `bot-guard`는 `open_pr`을 `base_moved`, `promote_deploy`와 `rollback_deploy`를 `head_moved`로 거부함 |
| 온톨로지의 판정을 믿는 범위 | 버전과 돌린 규칙의 목록을 고정한 정의와 견줌 | 정의가 다르거나 규칙을 모르는 판이 답해도 통과로 읽지 않음 |
| 켜는 방법 | 규칙 파일의 `sign_check` | 켜지 않은 액션의 동작은 그대로임. 액션마다 켤 수 있음 |
| 정책 승인 | 이 설정은 쓰지 않고 판정(`signJudge`)만 함께 씀 | 사람 승인과 정책 승인의 기준이 갈라지지 않음. `post_review_comment`를 켤지는 #15에서 사람이 정함 |

### 정책 승인 (#15)

`approval/policy.go`의 `Gate.ApprovePolicy`. 접수(`internal/service/policy.go`)가 부름.

- 순서: 접수 저장 → `PolicyChecker`(sign 단계 규칙, 지금 커밋) → 게이트 검사 → 선점 → `IssuePolicy` → 전달
- 게이트 검사는 사람 승인과 같은 함수(`Gate.blocked`). 더해서 액션이 `PolicyAction`이고 `Handler.Policy`이며 필요한 승인이 1, 다른 승인자가 없고 `BoundSHA`가 있어야 함
- 선점은 `AddApproval`로 함. 정책 승인자가 `approval_approvers`에 남고 겹친 접수는 한쪽만 서명함
- `Handler.Policy`인 행동은 사람의 승인과 거절을 `ErrNotAllowed`로 거부함
- 허용 액션은 네 곳이 따로 막음: 정의 읽기(`Submission.check`), 규칙 파일(`checkRules`), 게이트(`PolicyAction`), 서명자(`signature/policy.go`)
- 응답은 접수의 상태와 모양을 그대로 씀. 새 코드 없음

| 경우 | 응답 | 다시 접수 |
|---|---|---|
| 규칙에 어긋남, 지금 커밋이 다름 | 422 `invalid_proposal` | 됨. 다시 확인함 |
| 확인하지 못함 | 503 `proposal_unavailable` | 됨 |
| 서명이나 전달 실패, 이미 발급함 | 409 `proposal_conflict` | 안 됨. 새 제안이 필요함 |

- `PolicyChecker`의 구현은 `NewPolicyChecker`(`internal/service/policy.go`). 온톨로지의 `sign-check` 답을 `signJudge`로 봄. 없이 이 액션을 켜면 `service.New`가 거부함
- 남겨 둘 시간은 `policyReserve` 7초. 확인한 뒤 선점하기 전에 `ApprovePolicy`가 제안을 한 번 더 읽어 사람 승인보다 2초 김. 확인 호출의 제한이 2초라 확인만 늦어서는 걸리지 않음
- 온톨로지가 첨부 규칙 둘(`paths_changed`, `comment_count`)을 돌리지 못해 지금은 켜도 서명하지 않음. 빠진 규칙을 접수 때의 판정으로 갈음하지 않음. 보안 경계가 바뀌는 일이라 #15에서 정함

### 결정 보내기 (#13)

`internal/service/decisions.go`의 `DecisionSender`가 저장된 결정을 온톨로지의 제안 기록에 보냄. 형식은 `docs/gate-api.md` 「결정 기록 API」.

- 보낼 것을 담는 테이블을 만들지 않음. 승인자 행, `rejected_at`, `finished_at`, `delivery_failed_at`에서 결정의 순서 있는 목록이 나옴(`approval.State.Decisions`). 목록은 뒤에만 늘어나므로 `decisions_done` 하나로 어디까지 보냈는지 셈. 결정과 보낼 것이 같은 행이라 둘이 어긋날 수 없음
- `FinishDecision`은 `decisions_done`이 바로 앞 번호일 때만 고침. 복제본 둘이 같은 결정을 보내도 한 번만 셈
- 클릭 처리 안에서 보내지 않음. 온톨로지의 지연이 버튼 응답과 서명에 들어오지 않게 함
- 전달 실패는 서명 뒤의 다른 결정으로 둠. `signed`를 이미 보낸 뒤에 실패를 적어도 목록의 앞이 바뀌지 않음
- 영구 거부는 상태와 코드를 함께 보고 판단함. 상태만 보면 결정 기록 API가 없는 온톨로지에 먼저 배포했을 때 밀린 결정을 모두 버림
- 거부된 결정도 `decisions_done`에 세고 `decision_refusal`에 `<kind> <코드>`를 남김. 승인 상태는 그대로라 `decisions_done`을 되돌리면 다시 보냄
- 기본은 끔. 켜기 전에 온톨로지가 결정 기록 API를 가진 판이어야 함

### 게시기가 읽는 승인 문서 (#52)

`internal/service/envelope.go`. 정의의 `executor`가 `publisher`인 액션의 문서는 폴더에 쓰지 않고 저장했다가 `GET /v1/approvals/{id}/envelope`로 내줌.

- `Handler.KeepEnvelope`면 게이트가 `EnvelopeStore.FinishSigned`로 서명 결과와 문서를 한 트랜잭션에 저장하고 `Result.Kept`만 돌려줌. 문서가 게이트 밖으로 나오지 않아 폴더에 쓸 수 없음
- 저장하지 못하면 서명 실패로 끝냄. 폴더로 넘기는 액션은 결과 기록이 실패해도 문서를 넘기지만, 이 액션은 저장이 곧 전달이라 넘길 길이 없음
- 커밋은 됐는데 응답만 잃으면 클릭 응답은 `sign_failed`, DB는 서명됨으로 남고 문서도 읽힘. 결정 기록에는 DB대로 `signed`가 감
- `bot-guard`가 실행하는 액션의 문서가 나가지 않게 네 곳에서 막음: 저장(`KeepEnvelope`가 `publisher`일 때만 참), 정의 읽기(`guard`, `publisher` 밖의 `executor`와 버전마다 `executor`가 다른 액션을 거부), 내줄 때 문서의 액션을 지금 정의로 다시 확인, 끈 채로는 게시기 액션을 켤 수 없음
- 내줄 때 이 게이트의 공개 키로 다시 검증함. 서명 키를 바꾸고 다시 띄우면 앞 키로 서명한 문서는 `no_envelope`. 새 제안을 만듦
- 호출자는 `runtime`. 이 키로는 클릭도 보낼 수 있으므로 워크플로 워커에 주지 않고 관문이 읽어 넘김

보관 기간은 제안 기한 + 1분.

- 문서의 기한은 제안 기한을 넘지 않고 게시기의 검증기도 기한이 지나면 거부함. 그 뒤에 둘 이유가 없음. 지금 `publisher`인 정의는 `expires_in` 1800초라 길어도 31분쯤이고, 다른 정의가 더해져도 `expires_in` 상한인 하루
- 읽어 갔다고 바로 지우지 않음. 응답을 잃으면 다시 읽을 수 없고 다시 서명하지도 않음
- 1분은 복제본 사이의 시계 차이. 앞선 복제본이 다른 복제본이 아직 내주는 문서를 지우지 않게 함
- 문서에는 `reason`과 인자가 들어 있어, 제안 내용을 DB에 두지 않는다는 #22의 규칙에서 기한이 있는 예외임. `guard` 액션에는 그대로 지켜짐
- 지운 행의 바이트는 Postgres의 `VACUUM`이나 SQLite의 페이지 재사용 전까지 파일에 남을 수 있음

### 승인자에게 보이는 근거 (ontology#33)

`internal/service/evidence.go`, `card/evidence.go`, `internal/proposalapi/evidence.go`. 기본은 끔.

| 항목 | 결정 | 이유 |
|---|---|---|
| 보이는 자리 | 누른 사람에게만 보이는 글(ephemeral). 관문이 넘긴 payload의 `response_url`로 보냄 | 근거는 사람마다 볼 수 있는 만큼만 옴. 방의 카드에 넣으면 못 보는 사람에게도 보임. 버튼 결과를 이미 이 자리에 보내고 있음 |
| 모달 | 쓰지 않음 | `views.open`은 Slack 토큰으로 부름. 게이트에는 토큰이 없고 관문에는 앱 수준 토큰만 있어 어느 쪽에서 열든 비밀값이 늘어남. `response_url`은 토큰이 필요 없음 |
| 보내는 쪽 | 게이트는 글만 만들어 답에 담음 | 직접 보내면 서명 키를 가진 프로세스가 바깥으로 나가는 길이 생김. 접수의 카드도 글만 돌려줌 |
| 승인 시점 | 첫 클릭은 근거를 보이고 두 번째 클릭이 승인 | 첫 클릭에 승인하면 근거를 볼 때는 이미 늦음 |
| 근거를 봤다는 표시 | 두 번째 버튼의 값에 본 근거의 해시. 누를 때 다시 읽어 견줌 | 상태를 DB에 두지 않음. 본 뒤에 바뀐 근거와 다른 사람이 본 버튼을 함께 걸러 냄 |
| 읽지 못할 때 | `evidence_unavailable`, 승인하지 않음 | 근거 없이 승인되는 길을 만들지 않음. 저장한 것이 없어 다시 누르면 됨 |
| 거절 | 근거를 기다리지 않음 | 실행을 막는 결정이라 온톨로지가 멈춰도 할 수 있어야 함 |

- 근거를 읽기 전에 `Gate.CheckCard`로 `ApproveCard`와 같은 검사(기한, 카드, 자기 승인, 역할, 중복)를 함. 서명 직전 확인(#13)만 하지 않음. 거부될 클릭에는 전과 같은 이유로 답하고 근거를 내주지 않음. 승인으로 세지 않으며, 두 번째 클릭은 `ApproveCard`가 처음부터 다시 봄
- 두 번째 클릭은 근거의 해시를 먼저 견줌. 같으면 바로 승인으로 넘어가고 다르면 검사를 거쳐 다시 보임
- 해시에는 상한에 걸려 보이지 않은 값도 들어감. `observed_at`은 다시 읽기만 해도 바뀌어 넣지 않음
- 시간: 근거를 읽고 보이는 일 전체 1.5초. 온톨로지의 기한은 1초이고 관문은 2초까지 기다리고 ack까지 3초 안에 끝냄. 두 번째 클릭의 승인은 전처럼 10초까지 마치므로, 온톨로지가 느리면 관문이 먼저 끊고 승인은 반영될 수 있음
- 근거의 글은 모두 `plain_text`. 카드와 같은 이스케이프를 쓰고 바깥 글자는 라벨 뒤에만 와서 줄을 새로 만들지 못함
- 500바이트, 24000바이트는 읽기 쉽게 고른 설계 값. Slack 상한(section 3000자, 블록 50개)과 카드의 상한(40000바이트) 안에 듦
- `runtime` 키로 볼 수 있는 것이 늘어남. 기다리는 제안의 근거 가운데 그 제안을 승인할 수 있는 사람에게 보이는 값. 클릭을 꾸며 낼 수 있는 키라 승인은 전부터 할 수 있었지만 온톨로지의 값은 볼 수 없었음. 켜기 전에 받아들일지 정해야 함
- `bot-runtime`이 할 일: `confirm`을 ack하고 `ephemeral_message`를 `response_url`로 보냄. 지금 버튼 결과가 지나는 `button_reply`는 DB 표라 이 글을 넣을 수 없음. 관문이 직접 보내면 `hooks.slack.com`으로 나가는 길이 관문에도 필요함

### 승인 문서 전달

정의의 `executor`가 `guard`인 액션에만 씀.

```go
// Delivery는 서명한 승인 문서를 실행기 쪽으로 넘긴다. 돌아오면 재시작해도 문서가 남아 있어야 한다.
type Delivery interface {
	Deliver(ctx context.Context, proposalID string, envelope []byte) error
}
```

`dirDelivery`(`internal/service/outbox.go`):

- 파일 이름 `<제안 ID의 SHA-256 16진>.json`, 내용은 봉투 바이트 그대로, 권한 0600
- 같은 폴더의 `.tmp-*`에 쓰고 `fsync` → `rename` → 폴더 `fsync`
- 시작할 때 폴더가 있고 쓸 수 있으며 다른 사용자(other) 권한이 없는지 확인. 폴더를 만들지 않음
- 읽는 쪽 규칙(`bot-guard`에 요청): `*.json`만 읽고, 실행 저장소에 선점을 남긴 뒤 지움. 두 프로세스는 같은 UID로 돎
- 전달에 실패하면 `failed`, `delivery_failed`. 문서를 다시 만들지 않음
- 폴더는 한 서버 안의 전달 방법. `bot-guard`가 HTTP로 받게 되면 `Delivery` 구현을 하나 더 만들어 바꿈. 그 전에는 `approval-gate`와 실행기를 같은 노드에 둠

### 설정

| 키 | 필수 | 형식 |
|---|---|---|
| `APPROVAL_LISTEN` | 예 | `<주소>:<포트>` |
| `APPROVAL_STORE` | 예 | `sqlite`, `postgres` |
| `APPROVAL_SQLITE_PATH` | `sqlite`일 때 | 파일 경로 |
| `APPROVAL_DATABASE_URL_FILE`, `APPROVAL_DATABASE_URL_ENV` | `postgres`일 때 하나 | 비밀값. 접속 문자열 |
| `APPROVAL_KEY_ID` | 예 | 서명 키 이름 |
| `APPROVAL_SEED_FILE`, `APPROVAL_SEED_ENV` | 하나 | 비밀값. 서명 시드 |
| `APPROVAL_MAX_TTL_SECS` | 예 | 1~86400. `guard.toml`의 `max_ttl_secs` 이하 |
| `APPROVAL_RULES_FILE` | 예 | 아래 「설정 파일」 |
| `APPROVAL_USERS_FILE` | 예 | 아래 「설정 파일」 |
| `APPROVAL_OWNERS_FILE` | `role_scope: target_owner`인 액션을 켤 때 | 아래 「설정 파일」 |
| `APPROVAL_SLACK_APP_ID` | 예 | 승인 앱의 `api_app_id` |
| `APPROVAL_CALLER_KEYS_FILE`, `APPROVAL_CALLER_KEYS_ENV` | 하나 | 비밀값. `{"ontology":["<16진 64자>"],"runtime":["..."]}` |
| `APPROVAL_PROPOSAL_API_URL` | 예 | `https://...` |
| `APPROVAL_PROPOSAL_API_KEY_FILE`, `APPROVAL_PROPOSAL_API_KEY_ENV` | 하나 | 비밀값. 16진 64자 |
| `APPROVAL_PROPOSAL_API_CA_FILE` | 아니오 | PEM. 사내 CA |
| `APPROVAL_OUTBOX_DIR` | 예 | 승인 문서 폴더 |
| `APPROVAL_OTLP_TRACES_URL` | 예 | `otelrecord.NewProvider`의 `EndpointURL` |
| `APPROVAL_SEND_DECISIONS` | 아니오 | `true`, `false`. 비우면 `false`이고 시작할 때 알림 |
| `APPROVAL_ENVELOPE_API` | 아니오 | `true`, `false`. 비우면 `false` |
| `APPROVAL_SHOW_EVIDENCE` | 아니오 | `true`, `false`. 비우면 `false` |
| `APPROVAL_REJECT_REASONS` | 아니오 | `true`, `false`. 비우면 `false` |

- `_ENV`는 값을 담은 다른 환경 변수의 이름. 그 이름은 `APPROVAL_`로 시작하지 않음
- 비밀값 파일은 소유자만 읽는 일반 파일(권한의 `0077` 비트가 0). 시드는 `signature.SeedFromFile`, `signature.SeedFromEnv`를 그대로 씀
- 표에 없는 `APPROVAL_` 키가 있으면 시작 실패. 오타로 설정이 빠지는 일을 잡음
- 접속 문자열은 `sslmode=verify-full`만 받음. 호스트가 루프백이거나 유닉스 소켓이면 예외. `pgxpool.ParseConfig` 결과에서 본 접속과 모든 대체 접속의 `TLSConfig`가 있고 `InsecureSkipVerify`가 거짓인지로 판단. `sslmode`를 비우면 평문 대체 접속이 생기므로 거부됨
- 기록기는 늘 붙음. `traceparent` 없는 제안은 접수되지 않음

설정 파일. 모두 `encoding/json/v2`로 읽고 모르는 필드와 중복 키를 거부함.

| 파일 | 모양 | 검사 |
|---|---|---|
| 규칙 | `{"create_issue":{"min_approvals":1,"skip_sign_rules":true}}` | 적은 액션만 켜짐. `min_approvals`는 정의의 `approvals`~16. `sign` 단계 규칙이 있으면 `sign_check`나 `skip_sign_rules`가 있어야 함. 승인자 명단은 적지 않음(#14) |
| 사용자 | `{"T0001/U0001":"person:alice"}` | 값은 `person:<id>` |
| 소유 팀(#30) | `{"jira_project_owners":{"PROJ":"team:devex"},"repo_owned_by":{"ai-workkit/bot-guard":"team:devex"}}` | 키 형식, 팀은 `team:<slug>`. 구성원은 적지 않음(#14). `role_scope: target_owner`인 액션을 켰는데 파일이 없으면 시작하지 않음 |

- 사용자 파일의 `person:<id>`는 접두사까지 128바이트 이하이고 제어 문자와 쉼표가 없어야 함. 승인 문서의 승인자 규칙과 같은 함수(`signature.CheckApproverName`)로 봄
- 액션 정의는 설정 파일이 아니라 실행 파일에 넣은 `defs/actions.json`에서 읽음(#13). `bot-guard`와 같은 커밋에서 같은 방법으로 만들어 카드 해시가 같음
- `ActionDetail.Params`는 정의의 파라미터 순서로 다시 놓음. JSON 객체의 순서를 원본이 지키지 않아도 문서의 키 순서가 정의와 같음. 정의에 없는 이름은 뒤에 붙여 `ErrCard`가 나게 둠

### 시작, 종료, 로그

- 시작 순서: 설정 → 설정 파일 → 비밀값 → 서명자 → 저장소 → 승인 문서 폴더 → 기록기 → 포트 열기
- 종료 코드: 0 정상 종료, 2 설정 오류, 1 그 밖의 실패
- `SIGTERM`, `SIGINT`: 새 연결을 막고 처리 중인 요청을 15초까지 기다린 뒤 span을 내보내고 저장소를 닫음
- HTTP 제한: `ReadHeaderTimeout` 5초, `ReadTimeout` 10초, `WriteTimeout` 15초, `IdleTimeout` 60초
- 로그는 표준 오류에 JSON 한 줄씩(`log/slog`). 포트를 열면 `addr` 필드에 실제 주소
- 요청 로그 필드: `path`, `caller`, `proposal_id`, `approver`, `outcome`, `code`, `approvals`, `required`, `duration_ms`. 서명 단계 규칙에 어긋났으면 `sign_rule`. 판단하지 못한 오류는 `err`에 문구
- 본문, `reason`, 인자, 키, 시드, 접속 문자열은 로그에 넣지 않음
- 판 번호는 `-ldflags "-X main.version=<값>"`. 비우면 `dev`

### 이미지와 OCI 차트의 범위

- 이미지와 차트는 이 저장소가 냄. `bot-deploy` ADR-0006이 서비스 저장소의 몫으로 정함
- #21에는 넣지 않고 새 이슈 하나로 나눔. 레지스트리 쓰기 권한과 배포 태그 규칙이 필요하고, 이미지·차트·마이그레이션이 한 묶음이어야 `bot-deploy`가 버전을 고정할 수 있음. 이 문서를 쓰는 작업에서는 이슈를 만들지 않음

| 항목 | 새 이슈가 따를 값 |
|---|---|
| 이미지 | `ghcr.io/ai-workkit/bot-approval`. `CGO_ENABLED=0` 정적 실행 파일, 루트가 아닌 사용자, 읽기 전용 루트 파일 시스템 |
| 이미지에 담는 것 | `approval-gate`, `approval-pubkey`, `migrations/` |
| 차트 | `oci://ghcr.io/ai-workkit/charts/bot-approval` |
| 차트에 담는 것 | Deployment, Service, NetworkPolicy(관문과 온톨로지만 접속), 승인 문서 볼륨. 마이그레이션 Job은 `bot-deploy#23` 방식 |
| 비밀값 | Secret을 환경 변수로 주입하고 `_ENV` 키를 씀 |

- 만든 것은 `Dockerfile`, `charts/bot-approval`(#47). 위 표에서 정하지 않은 것

| 항목 | 결정 | 이유 |
|---|---|---|
| 발행 시점 | 사람이 `main`에서 실행할 때만 | 레지스트리에 올린 이름과 공개 범위는 되돌리기 어려움. `bot-deploy`가 고정할 커밋만 있으면 됨 |
| 승인 문서 폴더의 권한 | init 컨테이너가 볼륨 안에 0700 폴더를 만듦(`prepare-outbox`) | 볼륨의 최상위 폴더는 다른 사용자 권한이 있음. 게이트의 폴더 검사를 풀지 않음 |
| 레플리카 | 1, `Recreate` | 승인 문서 볼륨이 `ReadWriteOnce` |
| 온톨로지의 CA | 필수 값 | 이미지에 시스템 인증서가 없음. 빠뜨리면 렌더링에서 실패 |
| NetworkPolicy의 상대 | 빈 라벨을 거부 | 빈 `podSelector`는 네임스페이스의 모든 파드를 뜻함 |

- 쿠버네티스에서 `_FILE`을 쓰지 않는 이유: `fsGroup`이 있으면 kubelet이 읽기 전용 볼륨 파일에 그룹 읽기(`0440`)를 더해 소유자 전용 검사에 걸림

### 파일별 변경

| 파일 | 변경 |
|---|---|
| `cmd/approval-gate/main.go`(신규) | 신호 처리, 설정 읽기, 조립, 종료 코드 |
| `cmd/approval-gate/main_test.go`(신규) | 실행 파일을 빌드해 띄우는 전체 시험 |
| `cmd/approval-gate/postgres_test.go`(신규, `integration`) | 같은 흐름을 Postgres로 |
| `internal/service/config.go`, `config_test.go`(신규) | 환경 변수, 비밀값, 접속 문자열 검사 |
| `internal/service/files.go`, `files_test.go`(신규) | 설정 파일 셋, 인자 순서 |
| `internal/service/service.go`, `service_test.go`(신규) | HTTP 처리, 응답 코드 |
| `internal/service/outbox.go`, `outbox_test.go`(신규) | `Delivery`, `dirDelivery` |
| `internal/service/testdata/interaction.json`(신규) | Slack 문서의 예를 따른 `block_actions` payload. 값은 가짜 |
| `internal/proposalapi/client.go`, `client_test.go`(신규) | 제안 API 클라이언트 |
| `reqauth/reqauth.go`, `reqauth_test.go`(신규) | 요청 서명과 확인 |
| `approval/roles.go`, `approval/roles_test.go`(신규) | `RoleChecker` |
| `approval/approval.go` | `Handler.Roles`, 승인과 거절의 권한 판단을 한 함수로 |
| `approval/event.go`, `approval/event_test.go` | `RefusalCode`, 거부 목록에 `ErrRoleUnavailable` |
| `botrecord/botrecord.go`, `botrecord/botrecord_test.go` | 코드 표 대신 `approval.RefusalCode` |
| `slackcb/payload.go`, `slackcb/payload_test.go` | `ParseInteraction(payload []byte) (Click, error)` 분리, `Click.AppID` 추가. `ParseBlockAction`은 form을 벗겨 이 함수를 부름 |
| `internal/pgtest/pgtest.go`(신규, `integration`) | `pgstore_test.go`의 컨테이너 기동과 새 DB 도우미 |
| `approval/pgstore/pgstore_test.go` | 위 도우미 사용. 시험 내용은 그대로 |
| `docs/gate-api.md`(신규) | 부르는 쪽이 볼 HTTP 인터페이스, 서명 규칙과 고정값, 응답 코드 |
| `README.md` | 실행 방법, 설정 표, 「아직 없는 것」, 거부 코드 `role_unavailable` |

- 의존성 추가 없음
- `payload_test.go`는 `Click`을 필드 이름 없이 만들어 필드를 더하면 컴파일이 깨짐. 이름을 적어 고침

### 안전장치별 테스트

안전장치를 빼면 적힌 테스트가 실패해야 함.

| 안전장치 | 빼는 방법 | 실패해야 하는 테스트 |
|---|---|---|
| 서명 없는 요청 거부 | `reqauth.Verify` 호출 삭제 | `TestServer_RejectsUnsigned` |
| 본문·경로·메서드·시각·호출자 변조 거부 | 서명 대상에서 항목 하나를 뺌 | `TestVerify_RejectsTampering/<항목>`, `TestSign_Golden` |
| 오래된 요청 거부 | 시각 검사 삭제 | `TestVerify_RejectsStale` |
| 호출자별 경로 제한 | 호출자 비교 삭제 | `TestServer_CallerCannotUseOtherPath` |
| 다른 Slack 앱의 버튼 거부 | `api_app_id` 비교 삭제 | `TestInteractions_RejectsOtherApp` |
| 모르는 사용자 거부 | 사용자 조회 실패를 Slack ID로 대신함 | `TestInteractions_RejectsUnknownUser` |
| 자기 승인 금지 | `on_behalf_of`를 버리고 `requested_by`만 씀 | `TestProposal_RequesterRules`, `TestBinary_ProposeApproveSign` |
| 역할 확인 실패 때 거부 | `ErrRoleUnavailable` 대신 통과 | `TestApprove_RoleCheckerDownRefuses`, `TestReject_RoleCheckerDownRefuses` |
| 클릭 시점의 역할로 판단(#14) | `definitionRoles`가 빈 역할을 받아들임 | `TestInteractions_RevokedRoleIsRefused`, `TestInteractions_IssueOwner` |
| 역할 확인 무응답 때 거부(#14) | `RoleSource`의 오류를 무시함 | `TestInteractions_NoAnswerIsRefused`, `TestBinary_RoleCheck` |
| 역할 확인 응답 검사(#14) | `Role`의 어긋난 응답 검사 삭제 | `TestRole_Refuses` |
| 소유 팀을 모르는 이슈의 승인 거부(#30) | `lookup`의 거부 분기 삭제 | `TestInteractions_IssueOwner`, `TestOwnerRoles_CloseIssue` |
| `close_issue`의 소유 팀을 온톨로지에서 읽음(#35) | `cmd/approval-gate/main.go`의 `Issues` 연결 삭제 | `TestBinary_CloseIssue` |
| 낡은 이슈로 소유 팀을 정하지 않음(#35) | `stale` 검사 삭제 | `TestIssue_Refuses`, `TestBinary_CloseIssue` |
| 접수 때 고정한 카드로만 승인 | 다시 접수할 때 카드 해시를 비교하지 않음 | `TestProposals_RepeatWithChangedCard` |
| 연결이 끊겨도 서명과 전달을 마침 | `WithoutCancel` 삭제 | `TestInteractions_FinishesAfterClientLeaves` |
| 기록 오류 때도 발급한 문서 전달 | 오류가 있으면 전달하지 않음 | `TestInteractions_DeliversWhenFinishFails` |
| 승인 문서가 반만 쓰인 채 보이지 않음 | 임시 파일 없이 최종 이름에 씀 | `TestDirDelivery_WriteFailureLeavesNoDocument` |
| 원본 API 평문 접속 거부 | 주소 검사 삭제 | `TestNew_RejectsPlainHTTP` |
| 원본 API 리다이렉트 거부 | `CheckRedirect` 삭제 | `TestProposal_DoesNotFollowRedirect` |
| 경로 조작 ID 거부 | ID 형식 검사 삭제 | `TestProposals_RejectsBadID` |
| 검증 없는 DB 접속 거부 | 접속 문자열 검사 삭제 | `TestConfig_RejectsUnverifiedDatabaseTLS` |
| 위험도별 승인 수 하한 | `risk` 비교 삭제 | `TestDefinitions_RejectsUnsupportedConditions` |
| 정의보다 적은 승인 수 거부(#13) | `checkRules`에서 정의의 `approvals` 비교 삭제 | `TestRules_OnlyTightenDefinition`, `TestRules_HighRiskNeedsTwo` |
| 정의의 기한 상한(#13) | 접수에서 `expires_in`으로 줄이지 않음 | `TestDefinitions_DecideApproval` |
| 확인하지 못했거나 어긋난 제안을 승인하지 않음(#13) | `ApproveCard`에서 `recheck`를 부르지 않음 | `TestRecheck_EveryApprovalReadsCommitAgain`, `TestSignCheck_RefusesBeforeSigning`, `TestSignCheck_EvidenceDoesNotWait` |
| 확인하는 동안 지난 기한(#13) | `recheck`에서 기한을 보지 않음 | `TestRecheck_ExpiresWhileChecking`, `TestSignCheck_ExpiresWhileChecking` |
| 서명할 시간이 없으면 선점하지 않음(#13) | `signReserve`를 보지 않거나 4초 아래로 줄임 | `TestSignCheck_ClaimsOnlyWithTimeToSign` |
| 겹친 클릭을 하나만 셈(#13) | `AddApproval`에서 중복을 보지 않음 | `TestRecheck_OverlappingClicksCountOnce` |
| 소유 팀을 모르는 액션의 승인 거부(#13) | `role_scope`를 보지 않음 | `TestDefinitions_DecideApproval` |
| 다른 액션의 정책 승인 거부(#15) | `ApprovePolicy`의 액션 비교, `Submission.check`나 `checkRules`의 0 검사 삭제 | `TestApprovePolicy_RefusesOtherActions`, `TestPolicy_OtherActionsCannotUseZeroApprovals` |
| 정책 승인의 커밋 묶기, 기한, 1회 발급(#15) | `ApprovePolicy`에서 `blocked`를 부르지 않음 | `TestApprovePolicy_Refusals`, `TestApprovePolicy_SignsOnce` |
| 확인 없는 정책 승인 거부(#15) | `CheckPolicy`의 오류를 무시함 | `TestPolicy_RefusesWithoutCheck`, `TestNew_PolicyNeedsChecker` |
| 정책 승인도 규칙을 모두 돌린 답에만 서명(#15) | `signJudge`의 검사를 하나씩 뺌 | `TestPolicyChecker_SignsOnlyAfterPass`, `TestBinary_PolicySignsOnlyAfterEveryRule` |
| 정책 승인도 서명할 시간이 없으면 선점하지 않음(#15) | `policyReserve`를 보지 않거나 6초 아래로 줄임 | `TestPolicyChecker_ClaimsOnlyWithTimeToSign` |
| 정책 승인 액션의 사람 클릭 거부(#15) | `authorize`에서 `Policy`를 보지 않음 | `TestApprovePolicy_HumanCannotDecide` |
| 게시기 액션의 문서를 폴더에 쓰지 않음(#52) | `issue`가 `Kept`일 때도 `Envelope`를 채움 | `TestKeepEnvelope_StoresInsteadOfReturning` |
| `guard` 액션의 문서를 저장하지 않음(#52) | `KeepEnvelope`를 늘 참으로 둠 | `TestEnvelope_GuardActionStaysOut`, `TestInteractions_ApproveAndSign` |
| 내줄 때 실행기, 제안 ID, 서명을 다시 확인(#52) | `checkEnvelope`의 검사를 하나씩 뺌 | `TestEnvelope_ChecksStoredDocumentAgain` |
| 서명 전 제안과 기한이 지난 문서 거부(#52) | `Finished`, `ExpiresAt` 검사 삭제 | `TestEnvelope_NotSigned`, `TestEnvelope_Expired` |
| 서명 결과와 문서를 함께 저장(#52) | `FinishSigned`를 두 문장으로 나눔 | `TestFinishSigned_IsAtomic` |
| 끈 채로 게시기 액션을 켜지 않음(#52) | `New`의 `Envelopes` 확인 삭제 | `TestEnvelope_OffByDefault` |
| 모르는 실행기 거부(#52) | `executor` 검사 삭제 | `TestDefinitions_Executor` |
| 모자란 권한으로 켜지 않음(#52) | `PrepareEnvelopes`의 권한 검사 삭제 | `TestPrepareEnvelopes_MissingGrant` |
| 기한이 지난 문서 삭제(#52) | `SweepEnvelopes`를 돌리지 않음 | `TestPostgres_SweepsExpiredEnvelopes`, `TestDeleteExpiredEnvelopes` |
| 근거를 보기 전에 승인하지 않음(ontology#33) | `interact`에서 `confirmEvidence`를 부르지 않음 | `TestEvidence_ShownBeforeApproval`, `TestBinary_ShowEvidence` |
| 본 뒤에 바뀐 근거로 승인하지 않음(ontology#33) | 근거 해시를 견주지 않음 | `TestEvidence_ChangedAfterSeen` |
| 다른 사람이 본 버튼으로 승인하지 않음(ontology#33) | 해시에서 `Viewer`를 뺌 | `TestEvidenceSHA256` |
| 근거를 읽지 못하면 승인하지 않음(ontology#33) | `Evidence`의 오류를 무시함 | `TestEvidence_UnreadableIsNotApproved` |
| 근거가 없는 답을 빈 근거로 읽지 않음(ontology#33) | `Client.Evidence`의 검사를 하나씩 뺌 | `TestEvidence_Refuses` |
| 승인할 수 없는 사람에게 근거를 내주지 않음(ontology#33) | `CheckCard`를 부르지 않음 | `TestEvidence_RefusedClickSeesNothing` |
| 누른 사람이 볼 수 있는 값만 보임(ontology#33) | `viewer`를 다른 값으로 바꿈 | `TestEvidence_ViewerIsTheClicker` |
| 관문의 기한 안에 답함(ontology#33) | `confirmTimeout`을 뺌(시험이 끝나지 않음) | `TestEvidence_AnswersWithinGatewayDeadline` |
| 근거의 값을 카드, 로그, DB에 남기지 않음(ontology#33) | 요청 로그에 답을 넣음 | `TestEvidence_ValuesStayInTheAnswer`, `TestBinary_ShowEvidence` |
| 바깥 글자가 Slack 문법이나 다른 줄이 되지 않음(ontology#33) | 이스케이프 삭제 | `TestNewEvidence_ExternalTextStaysText` |
| Slack 상한을 지키고 줄인 것을 알림(ontology#33) | 상한이나 안내문 삭제 | `TestNewEvidence_FitsSlackLimits` |
| 모르는 거절 이유 거부 | `ParseRejectValue`의 코드 확인 삭제 | `TestParseBlockAction/모르는_이유`, `TestReasons_RefusedClicks` |
| 고른 값과 버튼 값을 섞어 읽지 않음 | `ParseInteraction`의 `a.Value == ""`나 `d == Reject` 확인 삭제 | `TestParseBlockAction` |
| 설정을 바꿔도 올린 카드가 살아 있음 | `Shown`이 번호 하나만 봄 | `TestReasons_ShownCardsSurviveSwitch`, `TestIssue_SignsShownTemplate` |
| 이유 때문에 거절을 잃지 않음 | 이유를 빼고 다시 보내지 않음 | `TestReasons_OldOntologyStillGetsRejection` |
| 모자란 권한으로 켜지 않음(거절 이유) | `PrepareRejectReasons`의 권한 검사 삭제 | `TestPrepareRejectReasons_MissingGrant` |
| Slack의 `option.value` 상한 | `MaxReasonProposalID` 확인 삭제 | `TestNew_ReasonOptionsFitSlack`, `TestReasons_LongIDKeepsButton` |
| 권한이 넓은 비밀값 파일 거부 | 권한 검사 삭제 | `TestConfig_RejectsReadableSecretFile` |
| 비밀값을 로그와 오류에 남기지 않음 | 오류에 읽은 값을 넣음 | `TestConfig_ErrorsHideSecrets`, `TestBinary_LogsHideSecretsAndContent` |
| 설정 오타 거부 | 모르는 키 검사 삭제 | `TestConfig_RejectsUnknownKey` |

테스트 내용:

- `TestBinary_ProposeApproveSign`: `go build -race`로 만든 실행 파일을 SQLite로 띄움. 가짜 원본은 `httptest.NewTLSServer`이고 인증서를 `APPROVAL_PROPOSAL_API_CA_FILE`로 줌
  1. 제안 접수 201, 같은 요청 200과 바이트까지 같은 본문
  2. 요청한 사람의 클릭은 `self_approval`, 첫 승인자는 `recorded`, 같은 사람의 두 번째 클릭은 `duplicate_click`
  3. `SIGTERM`으로 끝내고(종료 코드 0) 같은 DB로 다시 띄움
  4. 원본의 `reason`을 바꾸면 409 `proposal_changed`, 되돌리고 둘째 승인자가 누르면 `signed`
  5. 폴더의 파일 하나를 `signature.Verifier`로 검증. 승인자 둘, 정의 순서의 `params`
  6. 다시 누르면 `already_executed`이고 파일은 그대로 하나
- `TestBinary_LogsHideSecretsAndContent`: 같은 흐름의 표준 오류와 DB 파일에서 시드, 키 셋, `reason`의 표시 문자열이 0건
- `TestInteractions_FinishesAfterClientLeaves`: 역할 확인에서 멈춘 동안 클라이언트가 연결을 끊고, 멈춤을 푼 뒤 문서가 전달되는지 확인
- `TestDirDelivery_WriteFailureLeavesNoDocument`: `dirDelivery`의 비공개 필드 `create func(dir string) (tempFile, error)`에 절반만 쓰고 오류를 내는 파일을 넣음. `*.json`이 0개
- `TestReplay_ChangesNothing`: 서명한 접수 요청과 클릭 요청을 같은 바이트로 다시 보내면 승인 수와 문서 수가 그대로
- `TestPostgres_ProposeApproveSign`(`integration`): 실행 파일 두 개를 같은 DB에 붙이고 마지막 승인 클릭 둘을 동시에 보냄. `signed` 하나, 문서 하나
- `TestRefusalCode_KeepsRecordValues`: 옮기기 전 코드 여덟 개의 값이 같음
- 클릭 요청은 `testdata/interaction.json`의 고정 값에서 사용자, 결정, 버튼 값만 바꿔 만듦. Slack 계정을 쓰지 않음

### 이슈 완료 조건과 대응

| 조건 | 테스트 |
|---|---|
| 실행 파일을 띄워 제안, 승인, 서명 문서 발급까지 한 번에 확인 | `TestBinary_ProposeApproveSign`, `TestPostgres_ProposeApproveSign` |

### 검증 명령

```sh
test -z "$(gofmt -l .)" && go vet -tags integration ./... && golangci-lint run --build-tags=integration
go test -race ./...
go test -race -tags integration ./...
CGO_ENABLED=0 go build -trimpath -o "$(mktemp -d)/approval-gate" ./cmd/approval-gate
git diff --exit-code origin/main -- signature
```

- 기대 결과: 모두 종료 코드 0, 건너뛴 테스트 없음

### 남는 것

- 요청 서명 방식과 접수 형식을 `bot-runtime`, `ontology`와 합의. 여기 적은 것은 이 저장소의 제안
- `ontology#31`의 제안 API와 접수 호출. 시험은 가짜 서버로 함
- 접수 응답의 `message`를 게시기에 넘기는 경로. `ontology`가 넘길지 게시기가 직접 받을지 정해지지 않음
- `bot-guard`가 승인 문서 폴더를 읽는 명령
- 이미지와 차트를 만드는 이슈
- 운영에서 켜는 조건: #13(서명 직전 검증 규칙)이 먼저
- 합의가 남으므로 구현 PR은 `Refs #21`로 엶

## 확인한 것

버리는 사본(Go 1.27.4, macOS arm64, Postgres 18 컨테이너)에서 확인함. 사본은 커밋하지 않음.

- 두 저장소가 `storetest.Run`의 지금 단언을 `Join`을 거쳐 통과
- 커밋 거부와 응답 유실에서 `Run` 0회. `inTx`가 커밋 오류를 버리게 고치면 두 시험 모두 실패
- 0003만 적용한 DB에서 접수와 승인이 되고, 0004 뒤 옛 행의 클릭은 `ErrProposalChanged`
- 열로 좁힌 `UPDATE` 권한으로 접수, 승인, 결과 기록이 되고 `required`, `expires_at`, `content_sha256`의 `UPDATE`와 `DELETE`는 권한 오류
- SQLite 판 2 파일을 판 3으로 올리면 승인자 기록이 남고, 작은 파일 하나에서 옛 `reason` 글자가 파일에 남지 않음
- 실행 파일로 접수, 자기 승인 거부, 재시작, 내용 변경 거부, 서명, `Verifier` 검증까지 통과. 마지막 클릭의 원본 읽기는 3번
- 내용 해시는 `shasum`, 요청 서명은 `openssl`로 다시 계산해 같은 값
- pgx 5.13.0에서 `sslmode`를 비우거나 `prefer`면 평문 대체 접속이 생기고, `require`와 `verify-ca`는 `InsecureSkipVerify`가 참. 형식이 틀린 접속 문자열의 오류는 비밀번호를 `xxxxx`로 가림
- 끝난 제안이 쌓였을 때 보낼 결정을 찾는 질의. 10만 건을 넣은 Postgres 컨테이너에서 0.14~0.58초(다른 작업이 함께 도는 기기). 느려지면 색인을 더함

## 확인 못 한 것

- 실제 Slack이 Socket Mode로 보내는 버튼 payload의 크기와 모양. 문서의 예로만 확인
- 관문을 거친 전체 응답 시간이 Slack의 3초 안에 드는지
- 실제 Slack에서 근거를 보이는 글의 모양과, 누른 사람에게만 보이는 글의 버튼을 눌렀을 때의 payload. Slack 문서는 `is_ephemeral`이 참인 예를 보이지 않음. 게이트는 `message`를 읽지 않으므로 없어도 됨
- 실제 온톨로지와 이어 근거를 읽는 것. 가짜 서버로 시험함
- 쿠버네티스에서 Secret 볼륨의 파일 권한. 소스 코드로만 확인
- PgBouncer transaction 모드에서 `pgstore`의 동작. `bot-deploy#25`에서 확인
- 네트워크 파일 시스템에서 `rename`과 폴더 `fsync`의 보장 [미확인]. 승인 문서 폴더는 로컬 디스크에 둠
- `TestInteractions_FinishesAfterClientLeaves`처럼 표에만 있고 사본에서 만들지 않은 시험의 안정성

## 다른 문서와 어긋난 곳

- `slackcb.NewHandler`의 본문 상한은 64KiB. 카드 글이 최대 40000바이트이고 form 인코딩에서 한글이 세 배로 늘어, 큰 카드의 버튼이 413이 될 수 있음. 이 서비스는 그 입구를 쓰지 않아 여기서 고치지 않음
- `ontology` ADR-0003은 검증 규칙이 서명 직전에도 돈다고 적음. #13 전에는 그 단계가 없음
- `bot-runtime` README는 승인 결과를 워크플로 신호로 받는다고 적음. 보내는 쪽 계약이 없어 여기서 다루지 않음

## 참고한 원문

- Socket Mode의 메시지 모양과 검증: https://docs.slack.dev/apis/events-api/using-socket-mode
- `block_actions` payload의 `message`: https://docs.slack.dev/reference/interaction-payloads/block_actions-payload
- 버튼 응답 3초, `response_url`(30분 동안 5번, 기본이 누른 사람에게만 보임): https://docs.slack.dev/interactivity/handling-user-interaction
- 버튼 글 75자, 값 2000자: https://docs.slack.dev/reference/block-kit/block-elements/button-element
- Postgres `DROP COLUMN`과 표 다시 쓰기: https://www.postgresql.org/docs/18/sql-altertable.html
- `FOR UPDATE`에 필요한 권한: https://www.postgresql.org/docs/18/sql-select.html
- SQLite `DROP COLUMN`: https://www.sqlite.org/lang_altertable.html
- `fsGroup`의 파일 권한 변경: https://github.com/kubernetes/kubernetes/blob/v1.36.0/pkg/volume/volume_linux.go
- `encoding/json/v2`: https://pkg.go.dev/encoding/json/v2
