package service

import (
	"context"
	"net/http"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/card"
	"github.com/ai-workkit/bot-approval/slackcb"
)

// confirmTimeout은 근거를 읽고 보이는 일 전체의 기한이다. 온톨로지의 기한은 1초이고 관문은 2초까지 기다린다.
// 승인을 적기 전이라 그만둬도 남는 것이 없다.
const confirmTimeout = 1500 * time.Millisecond

// EvidenceSource는 제안의 근거를 viewer가 볼 수 있는 만큼 읽는다. 읽지 못했거나 답이 근거를 담지 않으면 오류다.
type EvidenceSource interface {
	Evidence(ctx context.Context, proposalID, viewer string) ([]card.Evidence, error)
}

type confirmBody struct {
	outcomeBody
	// Message는 누른 사람에게만 보일 글이다. 그 사람이 볼 수 있는 값이 들어 있다.
	Message card.Message `json:"ephemeral_message"`
}

// confirmEvidence는 누른 사람이 지금 근거를 이미 보고 누른 승인일 때만 confirmed가 참이다. 아니면 승인하지 않고 근거를 보인다.
// 근거를 본 버튼에는 그때 본 것의 해시가 있고, 다시 읽은 근거의 해시와 같아야 한다.
func (s *server) confirmEvidence(ctx context.Context, click slackcb.Click, approver string, e *entry) (code int, out any, confirmed bool) {
	ctx, cancel := context.WithTimeout(ctx, confirmTimeout)
	defer cancel()
	view := card.EvidenceView{ProposalID: click.ProposalID, CardSHA256: click.CardSHA256, Viewer: approver, Again: click.EvidenceSHA256 != ""}
	unavailable := func(err error) (int, any, bool) {
		code, out := fail(e, http.StatusServiceUnavailable, codeEvidenceUnavailable, err)
		return code, out, false
	}
	var evidence []card.Evidence
	var err error
	if view.Again {
		if evidence, err = s.Evidence.Evidence(ctx, click.ProposalID, approver); err != nil {
			return unavailable(err)
		}
		sum, err := view.EvidenceSHA256(evidence)
		if err != nil {
			return unavailable(err)
		}
		if sum == click.EvidenceSHA256 {
			return 0, nil, true
		}
	}
	// 승인할 수 없는 사람에게는 근거를 내주지 않고 이유를 바로 답한다.
	rec, err := s.gate.CheckCard(ctx, click.ProposalID, approver, "", click.CardSHA256)
	e.approvals, e.required = len(rec.Approvers), rec.Proposal.Required
	if err != nil {
		code, out := s.refused(e, approval.Result{Approvals: e.approvals, Required: e.required}, err)
		return code, out, false
	}
	if !view.Again {
		if evidence, err = s.Evidence.Evidence(ctx, click.ProposalID, approver); err != nil {
			return unavailable(err)
		}
	}
	view.Action, view.Target = rec.Proposal.Action, rec.Proposal.Target
	msg, err := card.NewEvidence(view, evidence)
	if err != nil {
		return unavailable(err)
	}
	e.outcome = outcomeConfirm
	if view.Again {
		e.code = codeEvidenceChanged
	}
	return http.StatusOK, confirmBody{outcomeBody{e.outcome, e.code, e.approvals, e.required}, msg}, false
}
