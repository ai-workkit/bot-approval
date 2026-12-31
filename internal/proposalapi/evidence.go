package proposalapi

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/url"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/card"
	"github.com/ai-workkit/bot-approval/internal/service"
)

// errInvalidEvidence에는 이유를 더하지 않는다. 값이 로그에 남지 않게 한다.
var errInvalidEvidence = errors.New("근거 응답을 쓸 수 없음")

var _ service.EvidenceSource = (*Client)(nil)

// evidenceResponse는 viewer를 준 200 응답에서 근거만 읽는다. 포인터라 빠진 필드와 null을 가려낸다. 모르는 필드는 무시한다.
type evidenceResponse struct {
	ProposalID *string `json:"proposal_id"`
	Evidence   *[]struct {
		State      *card.EvidenceState       `json:"state"`
		Type       string                    `json:"type"`
		ID         string                    `json:"id"`
		ObservedAt *time.Time                `json:"observed_at"`
		Stale      jsontext.Value            `json:"stale"` // null은 뜻이 있고 빠진 것은 오류다
		Changed    *[]string                 `json:"changed"`
		Omitted    *[]string                 `json:"omitted"`
		Now        map[string]jsontext.Value `json:"now"`
		Then       map[string]jsontext.Value `json:"then"`
	} `json:"evidence"`
}

// Evidence는 service.EvidenceSource 구현이다. viewer를 모르는 판의 온톨로지는 evidence를 주지 않으므로 오류다.
func (c *Client) Evidence(ctx context.Context, id, viewer string) ([]card.Evidence, error) {
	var r evidenceResponse
	path := "/v1/proposals/" + url.PathEscape(id) + "?" + url.Values{"viewer": {viewer}}.Encode()
	if err := c.get(ctx, path, approval.ErrUnknownProposal, errInvalidEvidence, &r); err != nil {
		return nil, err
	}
	if r.ProposalID == nil || *r.ProposalID != id || r.Evidence == nil {
		return nil, errInvalidEvidence
	}
	out := []card.Evidence{}
	for _, e := range *r.Evidence {
		if e.State == nil || e.Changed == nil || e.Omitted == nil {
			return nil, errInvalidEvidence
		}
		got := card.Evidence{State: *e.State, Changed: *e.Changed, Omitted: *e.Omitted, Now: e.Now, Then: e.Then, Type: e.Type, ID: e.ID}
		switch string(e.Stale) {
		case "null":
		case "true", "false":
			got.Stale = new(string(e.Stale) == "true")
		default:
			return nil, errInvalidEvidence
		}
		switch got.State {
		case card.EvidenceUnavailable:
			// 볼 수 없는 근거의 값이 딸려 와도 넘기지 않는다.
			out = append(out, card.Evidence{State: got.State})
			continue
		case card.EvidenceSame, card.EvidenceChanged, card.EvidenceDeleted:
		default:
			return nil, errInvalidEvidence
		}
		if e.ObservedAt == nil || got.Type == "" || got.ID == "" ||
			(got.State == card.EvidenceDeleted) != (got.Now == nil) || (got.State == card.EvidenceChanged) != (len(got.Changed) > 0) {
			return nil, errInvalidEvidence
		}
		got.ObservedAt = *e.ObservedAt
		out = append(out, got)
	}
	return out, nil
}
