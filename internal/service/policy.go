package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/card"
	"github.com/ai-workkit/bot-approval/signature"
)

// PolicyChecker는 정책 승인 직전에 정의의 sign 단계 규칙을 모두 돌리고 대상의 지금 커밋을 읽는다.
// 규칙에 어긋나면 ErrPolicyRefused, 확인하지 못하면 그 밖의 오류다. 한 규칙이라도 돌리지 못하면 확인하지 못한 것이다.
type PolicyChecker interface {
	CheckPolicy(ctx context.Context, p approval.Proposal, c signature.Card) (currentSHA string, err error)
}

// ErrPolicyRefused는 제안이 정의의 sign 단계 규칙에 어긋난다는 거부다.
var ErrPolicyRefused = errors.New("정책 승인 규칙에 어긋남")

// policyReserve는 확인을 마쳤을 때 남아 있어야 하는 시간이다. 사람 승인과 달리 선점하기 전에 제안을 한 번 더 읽는다.
const policyReserve = signReserve + 2*time.Second

type policyChecker struct{ signJudge }

// NewPolicyChecker는 사람 승인의 서명 직전 확인과 같은 답을 같은 기준으로 보는 PolicyChecker다.
func NewPolicyChecker(checker SignChecker, files Files) PolicyChecker {
	return policyChecker{signJudge{checker, files}}
}

func (c policyChecker) CheckPolicy(ctx context.Context, p approval.Proposal, shown signature.Card) (string, error) {
	sha, err := c.judge(ctx, p, shown, policyReserve)
	if errors.Is(err, approval.ErrSignRule) {
		return "", fmt.Errorf("%w: %w", ErrPolicyRefused, err)
	}
	return sha, err
}

// policy는 사람 대신 정책이 승인하는 액션의 규칙인지다. checkRules가 PolicyAction만 0을 받는다.
func (r Rule) policy() bool { return r.MinApprovals == 0 }

// accepted는 접수를 마친 제안의 응답이다. 정책 승인 액션이면 여기서 승인하고 문서를 전달한다.
func (s *server) accepted(ctx context.Context, e *entry, status int, p approval.Proposal, c signature.Card, msg card.Message) (int, any) {
	if s.Files.Rules[p.Action].policy() {
		if code, body, ok := s.approvePolicy(ctx, e, p, c); !ok {
			return code, body
		}
	}
	return status, proposalBody{ProposalID: p.ID, CardSHA256: p.CardSHA256, Message: msg}
}

func (s *server) approvePolicy(ctx context.Context, e *entry, p approval.Proposal, c signature.Card) (int, any, bool) {
	refused := func(status int, code string, err error) (int, any, bool) {
		st, body := fail(e, status, code, err)
		return st, body, false
	}
	// 부른 쪽이 먼저 끊어도 선점한 제안의 서명과 전달을 마친다.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), clickTimeout)
	defer cancel()
	currentSHA, err := s.Policy.CheckPolicy(ctx, p, c)
	switch {
	case errors.Is(err, ErrPolicyRefused):
		e.signRule = refusedRule(err)
		return refused(http.StatusUnprocessableEntity, codeInvalidProposal, err)
	case err != nil:
		return refused(http.StatusServiceUnavailable, codeProposalUnavailable, err)
	}
	defer s.Decided()
	e.approver = signature.PolicyApprover(p.Action, c.Action.Version)
	res, err := s.gate.ApprovePolicy(ctx, p.ID, e.approver, currentSHA, p.CardSHA256)
	e.approvals = res.Approvals
	if res.Kept {
		e.outcome = outcomeSigned
		return 0, nil, true
	}
	if res.Envelope != "" {
		// 결과 기록이 실패해도 서명은 끝났고 다시 발급하지 않으므로 전달한다.
		if derr := s.deliver(ctx, p.ID, res.Envelope); derr != nil {
			return refused(http.StatusConflict, codeProposalConflict, errors.Join(err, fmt.Errorf("승인 문서 전달 실패: %w", derr)))
		}
		e.outcome, e.err = outcomeSigned, err
		return 0, nil, true
	}
	switch {
	case errors.Is(err, approval.ErrProposalUnavailable), errors.Is(err, approval.ErrProposalChanged):
		st, body := storeError(e, err)
		return st, body, false
	case errors.Is(err, approval.ErrExpired):
		return refused(http.StatusUnprocessableEntity, codeExpired, nil)
	case errors.Is(err, approval.ErrSHAMismatch):
		return refused(http.StatusUnprocessableEntity, codeInvalidProposal, err)
	case errors.Is(err, approval.ErrSignFailed), approval.RefusalCode(err) != "other":
		return refused(http.StatusConflict, codeProposalConflict, err)
	}
	return refused(http.StatusServiceUnavailable, codeStoreUnavailable, err)
}
