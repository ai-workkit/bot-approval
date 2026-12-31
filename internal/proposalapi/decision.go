package proposalapi

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/internal/service"
)

var errInvalidRecorded = errors.New("결정 기록 응답을 쓸 수 없음")

var _ service.DecisionAPI = (*Client)(nil)

type decisionRequest struct {
	Kind    approval.EventKind `json:"kind"`
	Actor   string             `json:"actor,omitempty"`
	Role    string             `json:"role,omitempty"`
	Refusal string             `json:"refusal,omitempty"`
	At      int64              `json:"at"`
}

// refusals는 같은 내용을 다시 보내도 답이 같은 거부다. 형식의 원본은 ontology api/openapi.yaml.
// 상태만 보지 않는다. 결정 기록 API가 없는 온톨로지나 중간 프록시의 404를 거부로 읽으면 결정을 잃는다.
var refusals = map[statusError]bool{
	{http.StatusBadRequest, "bad_request"}:          true,
	{http.StatusNotFound, "unknown_proposal"}:       true,
	{http.StatusConflict, "proposal_closed"}:        true,
	{http.StatusRequestEntityTooLarge, "too_large"}: true,
}

// Decide는 결정 하나를 보낸다. 온톨로지가 받지 않으면 *service.DecisionRefusedError이고, 그 밖의 오류는 다시 보내면 된다.
func (c *Client) Decide(ctx context.Context, id string, d approval.Decision) error {
	body, err := json.Marshal(decisionRequest{Kind: d.Kind, Actor: d.Actor, Role: d.Role, Refusal: d.Refusal, At: d.At.Unix()})
	if err != nil {
		return err
	}
	var r struct {
		Status string `json:"status"`
	}
	err = c.send(ctx, http.MethodPost, "/v1/proposals/"+url.PathEscape(id)+"/decisions", body, nil, errInvalidRecorded, &r)
	if status, ok := errors.AsType[*statusError](err); ok && refusals[*status] {
		return &service.DecisionRefusedError{Code: status.code}
	}
	if err == nil && r.Status == "" {
		return errInvalidRecorded
	}
	return err
}
