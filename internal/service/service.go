package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/card"
	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/ai-workkit/bot-approval/signature"
	"github.com/ai-workkit/bot-approval/slackcb"
)

const (
	maxProposalBytes    = 4 << 10
	maxInteractionBytes = 256 << 10
	clickTimeout        = 10 * time.Second
	readyTimeout        = 2 * time.Second
)

// proposalIDRE는 승인 문서보다 좁다. ID가 제안 API의 경로에 들어간다.
var proposalIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// 응답 코드. docs/gate-api.md의 표와 같다.
const (
	codeUnauthorized        = "unauthorized"
	codeWrongCaller         = "wrong_caller"
	codeTooLarge            = "too_large"
	codeBadRequest          = "bad_request"
	codeUnknownProposal     = "unknown_proposal"
	codeProposalConflict    = "proposal_conflict"
	codeProposalChanged     = "proposal_changed"
	codeInvalidProposal     = "invalid_proposal"
	codeUnknownAction       = "unknown_action"
	codeBoundSHAUnsupported = "bound_sha_unsupported"
	codeCardTooLarge        = "card_too_large"
	codeExpired             = "expired"
	codeProposalUnavailable = "proposal_unavailable"
	codeStoreUnavailable    = "store_unavailable"
	codeRoleUnavailable     = "role_unavailable"
	codeSignCheckFailed     = "sign_check_unavailable"
	codeWrongApp            = "wrong_app"
	codeUnknownUser         = "unknown_user"
	codeSignFailed          = "sign_failed"
	codeDeliveryFailed      = "delivery_failed"
	codeNotSigned           = "not_signed"
	codeNoEnvelope          = "no_envelope"
	codeEvidenceUnavailable = "evidence_unavailable"
	codeEvidenceChanged     = "evidence_changed"

	outcomeRecorded = "recorded"
	outcomeSigned   = "signed"
	outcomeRejected = "rejected"
	outcomeRefused  = "refused"
	outcomeFailed   = "failed"
	outcomeConfirm  = "confirm"
)

// Deps는 서비스를 조립하는 값이다.
type Deps struct {
	States     approval.StateStore
	Source     approval.ProposalSource
	Signer     *signature.Signer
	Files      Files
	Roles      RoleSource
	Issues     IssueSource       // nil이면 close_issue를 승인할 수 없다
	Policy     PolicyChecker     // nil이면 정책 승인 액션을 켤 수 없다
	Sign       SignChecker       // nil이면 규칙 파일에 sign_check를 적은 액션을 켤 수 없다
	Recorder   approval.Recorder // nil이면 기록하지 않음
	AppID      string            // 승인 앱의 api_app_id
	CallerKeys map[string][]reqauth.Key
	Delivery   Delivery
	Envelopes  approval.EnvelopeStore // States와 같은 DB. nil이면 조회 API가 없고 게시기가 실행하는 액션을 켤 수 없다
	Evidence   EvidenceSource         // nil이면 근거를 보이지 않고 첫 클릭에 승인한다
	Reasons    bool                   // 새로 접수하는 제안의 카드에서 이유를 골라 거절한다
	Log        *slog.Logger
	Now        func() time.Time // nil이면 time.Now
	Decided    func()           // 결정이 저장됐을 수 있을 때 부른다. nil이면 부르지 않음
}

type server struct {
	Deps
	store    approval.Store
	gate     *approval.Gate
	worker   *slackcb.Worker
	verifier *signature.Verifier
}

// New는 게이트를 조립하고 HTTP 처리를 돌려준다.
func New(d Deps) (http.Handler, error) {
	if d.Signer == nil || d.Roles == nil || d.Delivery == nil || d.Log == nil || d.AppID == "" || len(d.CallerKeys) == 0 {
		return nil, errors.New("service: Signer, Roles, Delivery, Log, AppID, CallerKeys가 모두 필요함")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Decided == nil {
		d.Decided = func() {}
	}
	store, err := approval.NewJoinedStore(d.States, d.Source)
	if err != nil {
		return nil, err
	}
	verifier, err := d.Signer.Verifier()
	if err != nil {
		return nil, err
	}
	gate := approval.New(store, d.Now).WithIssuer(d.Signer).WithEnvelopes(d.Envelopes)
	if d.Recorder != nil {
		gate.WithRecorder(d.Recorder)
	}
	roles := definitionRoles{roles: d.Roles, owners: d.Files.Owners, issues: d.Issues, card: d.Signer.Card, submission: d.Files.Submission}
	for action, rule := range d.Files.Rules {
		policy := rule.policy()
		if policy && d.Policy == nil {
			return nil, fmt.Errorf("service: %q는 sign 단계 규칙과 지금 커밋을 확인할 PolicyChecker 없이 켤 수 없음", action)
		}
		var recheck func(context.Context, approval.Proposal) (string, error)
		if rule.SignCheck {
			if d.Sign == nil {
				return nil, fmt.Errorf("service: %q는 sign 단계 규칙과 지금 커밋을 확인할 SignChecker 없이 켤 수 없음", action)
			}
			recheck = signRecheck{signJudge{d.Sign, d.Files}, roles.shownCard}.check
		}
		publisher := d.Files.publisher[action]
		if publisher && d.Envelopes == nil {
			// 받아 주면 그 문서가 bot-guard 폴더로 간다.
			return nil, fmt.Errorf("service: %q는 게시기가 실행하는 액션이라 APPROVAL_ENVELOPE_API 없이 켤 수 없음", action)
		}
		// 발급기가 있어 Run은 불리지 않는다. 실행은 승인 문서를 검증하는 쪽이 한다.
		gate.Register(action, approval.Handler{Roles: roles, Recheck: recheck, MinApprovals: rule.MinApprovals, Policy: policy, KeepEnvelope: publisher})
	}
	s := &server{Deps: d, store: store, gate: gate, worker: &slackcb.Worker{Gate: gate}, verifier: verifier}

	mux := http.NewServeMux()
	mux.Handle("POST /v1/proposals", s.route(CallerOntology, maxProposalBytes, s.propose))
	mux.Handle("POST /v1/interactions", s.route(CallerRuntime, maxInteractionBytes, s.interact))
	if d.Envelopes != nil {
		mux.Handle("GET /v1/approvals/{id}/envelope", s.route(CallerRuntime, 0, s.envelope))
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		s.write(w, http.StatusOK, status{"ok"})
	})
	mux.HandleFunc("GET /readyz", s.ready)
	return mux, nil
}

type status struct {
	Status string `json:"status"`
}

type errorBody struct {
	Code string `json:"code"`
}

type proposalBody struct {
	ProposalID string       `json:"proposal_id"`
	CardSHA256 string       `json:"card_sha256"`
	Message    card.Message `json:"message"`
}

type outcomeBody struct {
	Outcome   string `json:"outcome"`
	Code      string `json:"code"`
	Approvals int    `json:"approvals"`
	Required  int    `json:"required"`
}

// entry는 요청 하나의 로그 필드다. 본문, reason, 인자, 비밀값은 담지 않는다.
type entry struct {
	proposalID, approver, outcome, code string
	signRule                            string // 어긋난 sign 단계 규칙의 ID
	approvals, required                 int
	err                                 error // 판단하지 못한 오류
}

type handlerFunc func(r *http.Request, body []byte, e *entry) (int, any)

func fail(e *entry, status int, code string, err error) (int, any) {
	e.code, e.err = code, err
	return status, errorBody{code}
}

// route는 본문 상한, 요청 서명, 호출자를 확인한 뒤 h를 부르고 로그를 남긴다.
func (s *server) route(want string, limit int64, h handlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var (
			e      entry
			caller string
			code   int
			out    any
		)
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			code, out = fail(&e, http.StatusRequestEntityTooLarge, codeTooLarge, nil)
		case err != nil:
			code, out = fail(&e, http.StatusBadRequest, codeBadRequest, err)
		default:
			caller, err = reqauth.Verify(s.CallerKeys, r, body, s.Now())
			switch {
			case err != nil:
				code, out = fail(&e, http.StatusUnauthorized, codeUnauthorized, nil)
			case caller != want:
				code, out = fail(&e, http.StatusForbidden, codeWrongCaller, nil)
			default:
				code, out = h(r, body, &e)
			}
		}
		s.write(w, code, out)
		attrs := []any{
			"path", r.URL.Path, "caller", caller, "proposal_id", e.proposalID, "approver", e.approver,
			"outcome", e.outcome, "code", e.code, "approvals", e.approvals, "required", e.required,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if e.signRule != "" {
			attrs = append(attrs, "sign_rule", e.signRule)
		}
		if e.err != nil {
			attrs = append(attrs, "err", e.err.Error())
		}
		s.Log.Info("request", attrs...)
	})
}

func (s *server) write(w http.ResponseWriter, code int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		s.Log.Error("응답 직렬화 실패", "err", err.Error())
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if _, err := w.Write(b); err != nil {
		s.Log.Info("응답 쓰기 실패", "err", err.Error())
	}
}

func (s *server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
	defer cancel()
	// 원본 API는 보지 않는다. 원본이 멈추면 모든 복제본이 함께 빠진다.
	if _, err := s.States.Get(ctx, ""); !errors.Is(err, approval.ErrUnknownProposal) {
		s.Log.Error("저장소를 읽지 못함", "err", errString(err))
		s.write(w, http.StatusServiceUnavailable, errorBody{codeStoreUnavailable})
		return
	}
	s.write(w, http.StatusOK, status{"ok"})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// storeError는 store.Get의 오류를 응답으로 바꾼다.
// ErrProposalUnavailable은 원인을 감싸므로 ErrUnknownProposal보다 먼저 본다.
func storeError(e *entry, err error) (int, any) {
	switch {
	case errors.Is(err, approval.ErrProposalUnavailable):
		return fail(e, http.StatusServiceUnavailable, codeProposalUnavailable, err)
	case errors.Is(err, approval.ErrProposalChanged):
		return fail(e, http.StatusConflict, codeProposalConflict, nil)
	}
	return fail(e, http.StatusServiceUnavailable, codeStoreUnavailable, err)
}

// propose는 POST /v1/proposals다. 요청에는 ID만 받고 내용은 원본에서 읽는다.
func (s *server) propose(r *http.Request, body []byte, e *entry) (int, any) {
	var req struct {
		ProposalID string `json:"proposal_id"`
	}
	if err := json.Unmarshal(body, &req, json.RejectUnknownMembers(true)); err != nil || !proposalIDRE.MatchString(req.ProposalID) {
		return fail(e, http.StatusBadRequest, codeBadRequest, nil)
	}
	id := req.ProposalID
	e.proposalID = id
	ctx := r.Context()

	p, err := s.Source.Proposal(ctx, id)
	if err != nil {
		return sourceError(e, err)
	}
	rec, err := s.store.Get(ctx, id)
	existing := err == nil
	if err != nil && !errors.Is(err, approval.ErrUnknownProposal) {
		return storeError(e, err)
	}
	rule, enabled := s.Files.Rules[p.Action]
	policy := enabled && rule.policy()
	if p.BoundSHA != "" && !policy && !rule.SignCheck {
		// 클릭 시점의 커밋을 읽지 않는 액션이라 받아도 승인될 수 없다.
		return fail(e, http.StatusUnprocessableEntity, codeBoundSHAUnsupported, nil)
	}
	c, err := s.Signer.Card(p)
	switch {
	case errors.Is(err, signature.ErrActionDef):
		return fail(e, http.StatusUnprocessableEntity, codeUnknownAction, err)
	case errors.Is(err, signature.ErrCard):
		return fail(e, http.StatusUnprocessableEntity, codeInvalidProposal, err)
	case err != nil:
		return sourceError(e, err)
	}
	c.Template = s.cardTemplate(p, policy)
	sum, err := c.SHA256()
	if err != nil {
		return fail(e, http.StatusUnprocessableEntity, codeInvalidProposal, err)
	}
	sub, ok := s.Files.Submission(p.Action, c.Action.Version)
	if !ok {
		return fail(e, http.StatusUnprocessableEntity, codeUnknownAction, nil)
	}
	if sub.BindSHA != bindNone && p.BoundSHA == "" {
		return fail(e, http.StatusUnprocessableEntity, codeInvalidProposal, errors.New("정의가 요구하는 bound_sha가 없음"))
	}
	if sub.BindSHA == bindNone && p.BoundSHA != "" {
		return fail(e, http.StatusUnprocessableEntity, codeBoundSHAUnsupported, nil)
	}
	p.CardSHA256 = sum
	if !existing {
		p.Required = max(rule.MinApprovals, 1) // 정책 승인자 하나도 저장소에는 승인 하나로 센다
		// 원본의 기한이 정의보다 길면 줄인다. 승인 문서의 시각과 같은 초 단위다.
		if limit := s.Now().Add(time.Duration(sub.ExpiresIn) * time.Second).Truncate(time.Second); p.ExpiresAt.After(limit) {
			p.ExpiresAt = limit
		}
		msg, err := s.message(c, p)
		if err != nil {
			return messageError(e, err)
		}
		e.required = p.Required
		err = s.gate.Propose(ctx, p)
		switch {
		case err == nil:
			e.outcome = "proposed"
			return s.accepted(ctx, e, http.StatusCreated, p, c, msg)
		case errors.Is(err, approval.ErrDuplicateProposal): // 같은 접수가 겹침
			if rec, err = s.store.Get(ctx, id); err != nil {
				return storeError(e, err)
			}
		case errors.Is(err, approval.ErrExpired):
			return fail(e, http.StatusUnprocessableEntity, codeExpired, nil)
		case errors.Is(err, approval.ErrInvalidProposal):
			return fail(e, http.StatusUnprocessableEntity, codeInvalidProposal, err)
		default:
			return fail(e, http.StatusServiceUnavailable, codeStoreUnavailable, err)
		}
	}
	// 접수 때 확정한 조건으로 같은 카드를 다시 만든다. 그 뒤에 Reasons가 바뀌었어도 카드는 접수 때의 것이다.
	p.Required, p.ExpiresAt, p.CardSHA256 = rec.Proposal.Required, rec.Proposal.ExpiresAt, rec.Proposal.CardSHA256
	c, ok = c.Shown(p.CardSHA256)
	if !ok {
		return fail(e, http.StatusConflict, codeProposalConflict, nil)
	}
	msg, err := s.message(c, p)
	if err != nil {
		return messageError(e, err)
	}
	e.approvals, e.required = len(rec.Approvers), p.Required
	if rec.Claimed || rec.Rejected || !s.Now().Before(rec.Proposal.ExpiresAt) {
		return fail(e, http.StatusConflict, codeProposalConflict, nil)
	}
	e.outcome = "repeated"
	return s.accepted(ctx, e, http.StatusOK, p, c, msg)
}

// cardTemplate은 새로 접수하는 카드의 템플릿이다. 메뉴에 담을 수 없는 긴 ID의 제안은 거절 버튼을 쓴다.
func (s *server) cardTemplate(p approval.Proposal, policy bool) int64 {
	if s.Reasons && !policy && len(p.ID) <= card.MaxReasonProposalID {
		return signature.CardTemplateReasons
	}
	return signature.CardTemplate
}

func (s *server) message(c signature.Card, p approval.Proposal) (card.Message, error) {
	if s.Files.Rules[p.Action].policy() {
		// 누를 사람이 없어 버튼을 만들지 않는다.
		return card.Message{Text: "정책 승인: " + p.Action, Blocks: []card.Block{}}, nil
	}
	return card.New(c, card.View{ProposalID: p.ID, RequestedBy: p.RequestedBy, Required: p.Required, ExpiresAt: p.ExpiresAt})
}

func messageError(e *entry, err error) (int, any) {
	if errors.Is(err, card.ErrTooLarge) {
		return fail(e, http.StatusUnprocessableEntity, codeCardTooLarge, err)
	}
	return fail(e, http.StatusUnprocessableEntity, codeInvalidProposal, err)
}

// sourceError는 접수 중에 원본을 읽다 난 오류다.
func sourceError(e *entry, err error) (int, any) {
	switch {
	case errors.Is(err, approval.ErrUnknownProposal):
		return fail(e, http.StatusNotFound, codeUnknownProposal, nil)
	case errors.Is(err, approval.ErrInvalidProposal):
		return fail(e, http.StatusUnprocessableEntity, codeInvalidProposal, err)
	}
	return fail(e, http.StatusServiceUnavailable, codeProposalUnavailable, err)
}

// deliver는 승인 문서를 넘긴다. 넘기지 못하면 그 사실을 적어 온톨로지에 실패로 알린다.
func (s *server) deliver(ctx context.Context, id, envelope string) error {
	err := s.Delivery.Deliver(ctx, id, []byte(envelope))
	if err == nil {
		return nil
	}
	if ferr := s.States.FailDelivery(ctx, id, s.Now()); ferr != nil {
		err = errors.Join(err, fmt.Errorf("전달 실패 기록 실패: %w", ferr))
	}
	return err
}

// interact는 POST /v1/interactions다. 결과를 응답에 담아야 해 요청 안에서 끝까지 처리한다.
func (s *server) interact(r *http.Request, body []byte, e *entry) (int, any) {
	click, err := slackcb.ParseInteraction(body)
	if err != nil {
		return fail(e, http.StatusBadRequest, codeBadRequest, nil)
	}
	e.proposalID = click.ProposalID
	if click.AppID != s.AppID {
		return fail(e, http.StatusForbidden, codeWrongApp, nil)
	}
	approver, ok := s.Files.Users[click.TeamID+"/"+click.UserID]
	if !ok {
		return fail(e, http.StatusForbidden, codeUnknownUser, nil)
	}
	e.approver = approver
	if s.Evidence != nil && click.Decision == slackcb.Approve {
		if code, out, confirmed := s.confirmEvidence(r.Context(), click, approver, e); !confirmed {
			return code, out
		}
	}

	// 부른 쪽이 먼저 끊어도 선점한 제안의 서명과 전달을 마친다.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), clickTimeout)
	defer cancel()
	defer s.Decided()
	res, err := s.worker.Handle(ctx, slackcb.Job{Click: click, Approver: approver, ReceivedAt: s.Now()})
	e.approvals, e.required = res.Approvals, res.Required

	done := func(outcome, code string, cause error) (int, any) {
		e.outcome, e.code, e.err = outcome, code, cause
		return http.StatusOK, outcomeBody{Outcome: outcome, Code: code, Approvals: res.Approvals, Required: res.Required}
	}
	if res.Kept {
		return done(outcomeSigned, "", err)
	}
	if res.Envelope != "" {
		// 결과 기록이 실패해도 서명은 끝났고 다시 발급하지 않으므로 전달한다.
		if derr := s.deliver(ctx, click.ProposalID, res.Envelope); derr != nil {
			return done(outcomeFailed, codeDeliveryFailed, errors.Join(err, derr))
		}
		return done(outcomeSigned, "", err)
	}
	switch {
	case err == nil && click.Decision == slackcb.Reject:
		return done(outcomeRejected, "", nil)
	case err == nil:
		return done(outcomeRecorded, "", nil)
	case errors.Is(err, approval.ErrSignFailed):
		return done(outcomeFailed, codeSignFailed, err)
	}
	return s.refused(e, res, err)
}

// refused는 게이트가 받지 않았거나 판단하지 못한 클릭의 답이다.
func (s *server) refused(e *entry, res approval.Result, err error) (int, any) {
	switch {
	case errors.Is(err, approval.ErrProposalUnavailable):
		return fail(e, http.StatusServiceUnavailable, codeProposalUnavailable, err)
	case errors.Is(err, approval.ErrProposalChanged):
		return fail(e, http.StatusConflict, codeProposalChanged, nil)
	case errors.Is(err, approval.ErrUnknownProposal):
		return fail(e, http.StatusNotFound, codeUnknownProposal, nil)
	case errors.Is(err, approval.ErrRoleUnavailable):
		return fail(e, http.StatusServiceUnavailable, codeRoleUnavailable, err)
	case errors.Is(err, approval.ErrSignCheckUnavailable):
		return fail(e, http.StatusServiceUnavailable, codeSignCheckFailed, err)
	case approval.RefusalCode(err) != "other" || errors.Is(err, approval.ErrUnknownAction):
		e.outcome, e.code, e.signRule = outcomeRefused, approval.RefusalCode(err), refusedRule(err)
		return http.StatusOK, outcomeBody{Outcome: e.outcome, Code: e.code, Approvals: res.Approvals, Required: res.Required}
	}
	return fail(e, http.StatusServiceUnavailable, codeStoreUnavailable, err)
}
