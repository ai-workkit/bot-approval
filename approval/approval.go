// Package approval은 버튼 콜백 뒤의 게이트다. 봇은 제안만 만들고, 실제 변경은
// 사람이 누른 뒤 이 게이트를 통과한 경우에만 등록된 핸들러가 한 번 실행한다.
//
// 게이트가 지키는 것:
//   - 승인자 재확인: 카드를 만든 시점이 아니라 누른 시점에 허용 목록을 다시 본다.
//   - 자기 승인 금지: 제안을 요청한 사람은 승인할 수 없다.
//   - 커밋 SHA 묶기: 승인은 제안이 만들어진 커밋에만 유효하다. 그 사이 대상이 바뀌면 무효.
//   - 만료: 기한이 지난 제안은 승인할 수 없다.
//   - N인 승인: 서로 다른 승인자가 정해진 수만큼 눌러야 한다.
//   - 1회 실행: 같은 제안은 한 번만 실행한다. 실패해도 다시 실행하지 않고 새 제안을 만들게 한다.
//   - 인자 재검증: 핸들러 등록 시 넣은 검사기가 실행 직전에 대상 값을 다시 본다.
package approval

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"
)

var (
	ErrUnknownProposal  = errors.New("없는 제안")
	ErrUnknownAction    = errors.New("등록되지 않은 행동")
	ErrNotAllowed       = errors.New("승인 권한 없음")
	ErrSelfApproval     = errors.New("요청한 사람은 승인할 수 없음")
	ErrSHAMismatch      = errors.New("승인한 커밋과 지금 커밋이 다름")
	ErrExpired          = errors.New("제안 기한 지남")
	ErrDuplicateClick   = errors.New("같은 사람이 이미 승인함")
	ErrAlreadyExecuted  = errors.New("이미 실행된 제안")
	ErrRejected         = errors.New("거절된 제안")
	ErrInvalidArguments = errors.New("실행 직전 인자 검사 실패")
	ErrSignFailed       = errors.New("승인 문서 서명 실패")

	ErrDuplicateProposal = errors.New("같은 ID의 제안이 이미 있음")
	ErrInvalidProposal   = errors.New("제안 형식 오류")
	ErrCardMismatch      = errors.New("승인한 카드와 제안의 카드가 다름")

	ErrSignRule             = errors.New("서명 직전 규칙에 어긋남")
	ErrSignCheckUnavailable = errors.New("서명 직전 규칙과 지금 커밋을 확인하지 못함")
)

// Proposal은 봇이 낸 변경 제안이다.
type Proposal struct {
	ID          string
	Action      string // 버튼 이름. 핸들러를 고르는 키
	Target      string
	Reason      string
	RequestedBy string // 원래 요청한 사람(bot.on_behalf_of)
	BoundSHA    string // 제안이 근거로 삼은 커밋. 없으면 빈 문자열
	ExpiresAt   time.Time
	Required    int // 필요한 서로 다른 승인자 수. 0이면 1
	// TraceParent는 제안을 만든 봇 실행의 W3C traceparent다. 기록기가 승인 경과를 같은 trace에 붙일 때 쓴다.
	TraceParent string
	// CardSHA256은 승인자에게 보여 준 카드의 해시(소문자 16진 64자)다. 게이트는 내용을 모르고 비교만 한다.
	CardSHA256 string

	// 실행 기록에만 남기는 출처. 승인 규칙, ContentSHA256, 카드, 승인 문서는 보지 않는다.
	ProposedBy string    // 제안한 봇(bot:<id>)이나 사람. 봇이 사람을 대신하면 RequestedBy와 다르다
	RecordedAt time.Time // 온톨로지가 제안을 기록한 때. 모르면 0
}

// Handler는 등록된 행동 하나다. Check는 실행 직전 인자 검사, Run은 실제 변경이다.
type Handler struct {
	Approvers func(approver string) bool
	Roles     RoleChecker // 있으면 Approvers를 보지 않는다
	Check     func(ctx context.Context, target string) error
	Run       func(ctx context.Context, target string) error
	// Recheck는 승인을 더하기 직전에 규칙을 다시 돌리고 대상의 지금 커밋을 읽는다. 있으면 부른 쪽이 넘긴 커밋을 보지 않는다.
	// 규칙에 어긋나면 ErrSignRule, 확인하지 못하면 그 밖의 오류다. 둘 다 승인으로 세지 않고 제안은 그대로 둔다.
	// 정책 승인은 부르지 않는다.
	Recheck func(ctx context.Context, p Proposal) (currentSHA string, err error)
	// MinApprovals는 이 행동에 필요한 최소 승인자 수다. 제안의 Required가 더 작으면 이 값으로 올린다.
	MinApprovals int
	// Policy면 사람은 승인도 거절도 하지 못하고 ApprovePolicy만 승인한다. PolicyAction 밖의 행동에는 효과가 없다.
	Policy bool
	// KeepEnvelope면 승인 문서를 Result에 담지 않고 서명 결과와 함께 EnvelopeStore에 저장한다.
	KeepEnvelope bool
}

var cardHashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Gate는 핸들러를 들고, 제안 상태는 Store에 맡긴다.
type Gate struct {
	mu       sync.RWMutex
	handlers map[string]Handler
	store    Store
	now      func() time.Time
	recorder Recorder
	issuer   Issuer
	// envelopes가 없으면 KeepEnvelope인 행동은 서명에 실패한다.
	envelopes EnvelopeStore
}

// New는 게이트를 만든다. store가 nil이면 NewMemStore, now가 nil이면 time.Now를 쓴다.
func New(store Store, now func() time.Time) *Gate {
	if store == nil {
		store = NewMemStore()
	}
	if now == nil {
		now = time.Now
	}
	return &Gate{handlers: map[string]Handler{}, store: store, now: now}
}

// Register는 버튼 이름에 핸들러를 붙인다.
func (g *Gate) Register(action string, h Handler) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.handlers[action] = h
}

func (g *Gate) handler(action string) (Handler, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	h, ok := g.handlers[action]
	return h, ok
}

// Propose는 봇의 제안을 받아 둔다. 등록되지 않은 행동, 빈 ID·요청자·대상, 이미 만료된 제안,
// 같은 ID의 제안은 받지 않는다.
func (g *Gate) Propose(ctx context.Context, p Proposal) error {
	h, ok := g.handler(p.Action)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownAction, p.Action)
	}
	for _, f := range []struct{ name, value string }{
		{"ID", p.ID}, {"RequestedBy", p.RequestedBy}, {"Target", p.Target},
	} {
		if f.value == "" {
			return fmt.Errorf("%w: %s 없음", ErrInvalidProposal, f.name)
		}
	}
	if !g.now().Before(p.ExpiresAt) {
		return ErrExpired
	}
	if p.TraceParent == "" && g.getRecorder() != nil {
		return fmt.Errorf("%w: TraceParent 없음", ErrInvalidProposal)
	}
	if g.getIssuer() != nil && !cardHashRE.MatchString(p.CardSHA256) {
		return fmt.Errorf("%w: CardSHA256 없음", ErrInvalidProposal)
	}
	p.Required = max(p.Required, h.MinApprovals, 1)
	if err := g.store.Create(ctx, p); err != nil {
		return err
	}
	now := g.now()
	g.emit(ctx, Event{Kind: EventProposed, Proposal: p, Actor: p.RequestedBy, Start: now, End: now})
	return nil
}

// Result는 승인 클릭 한 번의 결과다.
type Result struct {
	Executed bool // 이번 클릭으로 실행됐나
	// Envelope는 이번 클릭으로 승인 수가 차서 발급한 서명된 승인 문서다. Issuer를 단 게이트에서만 채워진다.
	Envelope string
	// Kept는 이번 클릭으로 발급한 승인 문서를 EnvelopeStore에 저장했다는 뜻이다. 이때 Envelope는 비어 있다.
	Kept      bool
	Approvals int // 지금까지 모인 승인 수
	Required  int
}

// Approve는 카드가 없는 제안의 승인이다. 카드가 있는 제안이면 ErrCardMismatch다.
func (g *Gate) Approve(ctx context.Context, id, approver, currentSHA string) (Result, error) {
	return g.ApproveCard(ctx, id, approver, currentSHA, "")
}

// ApproveCard는 카드의 승인 버튼 콜백이다. currentSHA는 콜백 시점에 다시 읽은 대상 커밋,
// cardSHA256은 누른 카드의 해시다.
// 승인 수가 채워지면 그 자리에서 한 번 실행한다.
//
// 만료·SHA·카드 해시·요청자는 제안이 만들어진 뒤 바뀌지 않아 저장소 밖에서 본다. Recheck는 그 뒤, 승인을 더하기 직전에 부른다.
// 선점·거절·중복 클릭은 바뀌는 값이라 AddApproval에서 저장소가 다시 본다.
func (g *Gate) ApproveCard(ctx context.Context, id, approver, currentSHA, cardSHA256 string) (Result, error) {
	h, rec, role, err := g.checkClick(ctx, id, approver, currentSHA, cardSHA256)
	res := Result{Approvals: len(rec.Approvers), Required: rec.Proposal.Required}
	if err != nil {
		return res, err
	}
	if err := g.recheck(ctx, h, rec.Proposal); err != nil {
		g.refuse(ctx, rec.Proposal, approver, res.Approvals, err)
		return res, err
	}
	var sign signFunc
	if issuer := g.getIssuer(); issuer != nil {
		sign = issuer.Issue
	}
	return g.approve(ctx, h, rec.Proposal, approver, role, res, sign)
}

// CheckCard는 같은 클릭을 ApproveCard가 받을지 보기만 한다. 승인으로 세지 않고, 거부하면 ApproveCard처럼 기록기에 알린다.
// Recheck는 부르지 않는다. 통과해도 승인된 것이 아니고 ApproveCard가 처음부터 다시 보며 Recheck도 부른다.
func (g *Gate) CheckCard(ctx context.Context, id, approver, currentSHA, cardSHA256 string) (Record, error) {
	_, rec, _, err := g.checkClick(ctx, id, approver, currentSHA, cardSHA256)
	return rec, err
}

// checkClick은 Recheck를 뺀, 승인을 더하기 전의 검사다. 거부하면 기록기에 알린다.
func (g *Gate) checkClick(ctx context.Context, id, approver, currentSHA, cardSHA256 string) (h Handler, rec Record, role string, err error) {
	if rec, err = g.store.Get(ctx, id); err != nil {
		return Handler{}, Record{}, "", err
	}
	p := rec.Proposal
	refuse := func(err error) (Handler, Record, string, error) {
		g.refuse(ctx, p, approver, len(rec.Approvers), err)
		return Handler{}, rec, "", err
	}
	h, ok := g.handler(p.Action)
	if h.Recheck != nil {
		currentSHA = p.BoundSHA // 받을 클릭인지 먼저 보고, 지금 커밋은 승인할 때 recheck가 읽어 견준다
	}
	if err := g.blocked(rec, approver, currentSHA, cardSHA256); err != nil {
		return refuse(err)
	}
	if !ok {
		return refuse(fmt.Errorf("%w: %s", ErrUnknownAction, p.Action))
	}
	if role, err = h.authorize(ctx, p, approver); err != nil {
		return refuse(err)
	}
	// Recheck의 답이 중복이라는 이유를 가리지 않게 먼저 본다. 겹친 클릭은 AddApproval이 다시 거른다.
	if slices.Contains(rec.Approvers, approver) {
		return refuse(ErrDuplicateClick)
	}
	return h, rec, role, nil
}

// blocked는 사람 승인과 정책 승인이 함께 거치는 검사다. 막을 이유가 없으면 nil이다.
func (g *Gate) blocked(rec Record, approver, currentSHA, cardSHA256 string) error {
	p := rec.Proposal
	switch {
	case rec.Claimed:
		return ErrAlreadyExecuted
	case rec.Rejected:
		return ErrRejected
	case !g.now().Before(p.ExpiresAt):
		return ErrExpired
	case p.moved(currentSHA):
		return fmt.Errorf("%w: 승인 대상 %s, 지금 %s", ErrSHAMismatch, p.BoundSHA, currentSHA)
	case p.CardSHA256 != cardSHA256:
		return ErrCardMismatch
	case approver == p.RequestedBy:
		return ErrSelfApproval
	}
	return nil
}

// moved는 묶은 커밋이 지금 커밋과 다른지다. 묶지 않은 제안은 늘 거짓이다.
func (p Proposal) moved(currentSHA string) bool { return p.BoundSHA != "" && p.BoundSHA != currentSHA }

// recheck는 Recheck를 부르고 그 커밋을 제안에 묶은 커밋과 견준다. Recheck가 없으면 통과한다.
// 확인하는 동안 기한이 지났으면 ErrExpired다. 선점한 뒤에 알면 서명 실패로 끝난다.
func (g *Gate) recheck(ctx context.Context, h Handler, p Proposal) error {
	if h.Recheck == nil {
		return nil
	}
	currentSHA, err := h.Recheck(ctx, p)
	switch {
	case errors.Is(err, ErrSignRule):
		return err
	case err != nil:
		return fmt.Errorf("%w: %w", ErrSignCheckUnavailable, err)
	case p.moved(currentSHA):
		return fmt.Errorf("%w: 승인 대상 %s, 지금 %s", ErrSHAMismatch, p.BoundSHA, currentSHA)
	case !g.now().Before(p.ExpiresAt):
		return ErrExpired
	}
	return nil
}

// signFunc는 선점한 제안의 승인 문서를 만든다.
type signFunc func(rec Record, now time.Time) ([]byte, error)

// approve는 검사를 마친 승인을 저장소에 더하고, 이번 승인으로 선점했으면 서명하거나 실행한다. sign이 nil이면 Run을 부른다.
func (g *Gate) approve(ctx context.Context, h Handler, p Proposal, approver, role string, res Result, sign signFunc) (Result, error) {
	approvals, claimed, err := g.store.AddApproval(ctx, p.ID, approver, role, g.now())
	if err != nil {
		if refusal(err) {
			g.refuse(ctx, p, approver, res.Approvals, err)
		}
		return res, err
	}
	res.Approvals = approvals
	at := g.now()
	g.emit(ctx, Event{Kind: EventApproval, Proposal: p, Actor: approver, Role: role, Approvals: approvals, Start: at, End: at})
	if !claimed {
		return res, nil
	}
	start := g.now()
	if err := h.precheck(ctx, p.Target); err != nil {
		return g.finish(ctx, res, p, approver, approvals, start, err)
	}
	if sign != nil {
		return g.issue(ctx, sign, h.KeepEnvelope, res, p, approver, approvals, start)
	}
	return g.finish(ctx, res, p, approver, approvals, start, h.Run(ctx, p.Target))
}

// precheck는 실행 직전 인자 검사다. Check가 없으면 통과한다.
func (h Handler) precheck(ctx context.Context, target string) error {
	if h.Check == nil {
		return nil
	}
	if err := h.Check(ctx, target); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArguments, err)
	}
	return nil
}

// finish는 선점한 실행의 결과를 기록기와 저장소에 남긴다.
func (g *Gate) finish(ctx context.Context, res Result, p Proposal, approver string, approvals int, start time.Time, runErr error) (Result, error) {
	end := g.now()
	res.Executed = runErr == nil
	e := Event{Kind: EventExecuted, Proposal: p, Actor: approver, Approvals: approvals, Start: start, End: end}
	if runErr != nil {
		e.Kind, e.Err = EventFailed, runErr
	}
	g.emit(ctx, e)
	if finErr := g.store.Finish(ctx, p.ID, runErr, end); finErr != nil {
		return res, errors.Join(runErr, fmt.Errorf("실행 결과 기록 실패: %w", finErr))
	}
	return res, runErr
}

// issue는 승인 수가 찬 제안에 서명한 승인 문서를 발급한다. 실행은 문서를 검증하는 쪽이 한다.
// 선점은 이미 끝났으므로 같은 제안에 두 번 서명하지 않는다. 문서를 잃어도 다시 발급하지 않고 새 제안을 만든다.
// keep이면 문서를 저장해야 발급한 것이다. 저장하지 못한 문서는 넘길 길이 없어 서명 실패로 끝낸다.
func (g *Gate) issue(ctx context.Context, sign signFunc, keep bool, res Result, p Proposal, approver string, approvals int, start time.Time) (Result, error) {
	rec, err := g.store.Get(ctx, p.ID)
	var envelope []byte
	if err == nil {
		envelope, err = sign(rec, g.now())
	}
	if err == nil && keep {
		err = g.keep(ctx, p.ID, envelope)
	}
	if err != nil {
		return g.finish(ctx, res, p, approver, approvals, start, fmt.Errorf("%w: %v", ErrSignFailed, err))
	}
	end := g.now()
	g.emit(ctx, Event{Kind: EventSigned, Proposal: p, Actor: approver, Approvals: approvals, Start: start, End: end})
	if keep {
		res.Kept = true
		return res, nil
	}
	res.Envelope = string(envelope)
	if finErr := g.store.Finish(ctx, p.ID, nil, end); finErr != nil {
		return res, fmt.Errorf("발급 결과 기록 실패: %w", finErr)
	}
	return res, nil
}

// refuse는 게이트 검사로 거부한 클릭을 기록기에 알린다.
func (g *Gate) refuse(ctx context.Context, p Proposal, actor string, approvals int, err error) {
	at := g.now()
	g.emit(ctx, Event{Kind: EventRefused, Proposal: p, Actor: actor, Approvals: approvals, Start: at, End: at, Err: err})
}

// Reject는 거절 버튼 콜백이다. 허용된 승인자만 거절할 수 있다.
func (g *Gate) Reject(ctx context.Context, id, approver string) error {
	return g.RejectWithReason(ctx, id, approver, "")
}

// RejectWithReason은 고른 이유의 코드를 함께 남기는 Reject다. 코드는 호출자가 확인한 값이고, 빈 값이면 이유가 없다.
func (g *Gate) RejectWithReason(ctx context.Context, id, approver, reason string) error {
	rec, err := g.store.Get(ctx, id)
	if err != nil {
		return err
	}
	p := rec.Proposal
	approvals := len(rec.Approvers)
	if rec.Claimed {
		g.refuse(ctx, p, approver, approvals, ErrAlreadyExecuted)
		return ErrAlreadyExecuted
	}
	h, ok := g.handler(p.Action)
	if !ok {
		err := fmt.Errorf("%w: %s", ErrUnknownAction, p.Action)
		g.refuse(ctx, p, approver, approvals, err)
		return err
	}
	role, err := h.authorize(ctx, p, approver)
	if err != nil {
		g.refuse(ctx, p, approver, approvals, err)
		return err
	}
	at := g.now()
	if err := g.store.Reject(ctx, id, approver, role, reason, at); err != nil {
		if refusal(err) {
			g.refuse(ctx, p, approver, approvals, err)
		}
		return err
	}
	if rec.Rejected {
		reason = "" // 저장소가 첫 거절을 그대로 두므로 그 이유도 바뀌지 않는다
	}
	g.emit(ctx, Event{Kind: EventRejected, Proposal: p, Actor: approver, Role: role, Reason: reason, Approvals: approvals, Start: at, End: at})
	return nil
}
