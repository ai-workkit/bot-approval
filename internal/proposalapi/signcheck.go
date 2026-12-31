package proposalapi

import (
	"context"
	"errors"
	"net/url"

	"github.com/ai-workkit/bot-approval/internal/service"
)

var (
	errNoSignCheck      = errors.New("온톨로지에 서명 직전 확인 API나 이 제안이 없음")
	errInvalidSignCheck = errors.New("서명 직전 확인 응답을 쓸 수 없음")
	errStaleSignCheck   = errors.New("온톨로지가 읽은 대상이 신선도 목표를 넘김")
)

var _ service.SignChecker = (*Client)(nil)

// signCheckResponse는 200 응답이다. 포인터라 빠진 필드와 null을 가려낸다. 모르는 필드는 무시한다.
type signCheckResponse struct {
	ProposalID *string   `json:"proposal_id"`
	Version    *string   `json:"action_type_version"`
	Checked    *[]string `json:"checked"`
	Refused    *string   `json:"refused"`
	CurrentSHA *string   `json:"current_sha"`
	Stale      *bool     `json:"stale"`
}

// CheckSign은 service.SignChecker 구현이다. 답을 캐시하지 않고, 갖춰지지 않은 답은 모두 오류다.
func (c *Client) CheckSign(ctx context.Context, id string) (service.SignCheck, error) {
	var r signCheckResponse
	if err := c.get(ctx, "/v1/proposals/"+url.PathEscape(id)+"/sign-check", errNoSignCheck, errInvalidSignCheck, &r); err != nil {
		return service.SignCheck{}, err
	}
	if r.ProposalID == nil || *r.ProposalID != id || r.Version == nil || r.Checked == nil || r.Refused == nil || r.CurrentSHA == nil || r.Stale == nil {
		return service.SignCheck{}, errInvalidSignCheck
	}
	// 수집이 밀린 커밋으로 견주면 이미 바뀐 대상에 서명한다.
	if *r.Stale {
		return service.SignCheck{}, errStaleSignCheck
	}
	return service.SignCheck{Version: *r.Version, Checked: *r.Checked, Refused: *r.Refused, CurrentSHA: *r.CurrentSHA}, nil
}
