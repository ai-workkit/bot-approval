package proposalapi

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"

	"github.com/ai-workkit/bot-approval/internal/service"
)

var (
	errNoRoleCheck = errors.New("온톨로지에 역할 확인 API가 없음")
	errInvalidRole = errors.New("역할 확인 응답을 쓸 수 없음")
)

var _ service.RoleSource = (*Client)(nil)

type roleRequest struct {
	Subject string   `json:"subject"`
	Roles   []string `json:"roles"`
	Team    string   `json:"team"`
}

// roleResponse는 200 응답이다. 포인터라 빠진 필드와 null을 가려낸다. 모르는 필드는 무시한다.
type roleResponse struct {
	Allowed *bool   `json:"allowed"`
	Role    *string `json:"role"`
}

// Role은 service.RoleSource 구현이다. 200이고 allowed가 참이며 물어본 역할일 때만 역할을 돌려준다.
// allowed가 거짓이면 빈 값이고, 그 밖의 응답과 무응답은 오류다.
func (c *Client) Role(ctx context.Context, subject string, roles []string, team string) (string, error) {
	body, err := json.Marshal(roleRequest{Subject: subject, Roles: roles, Team: team})
	if err != nil {
		return "", err
	}
	var r roleResponse
	if err := c.send(ctx, http.MethodPost, "/v1/authz/role-check", body, errNoRoleCheck, errInvalidRole, &r); err != nil {
		return "", err
	}
	switch {
	case r.Allowed == nil || r.Role == nil,
		*r.Allowed && !slices.Contains(roles, *r.Role),
		!*r.Allowed && *r.Role != "":
		return "", errInvalidRole
	}
	return *r.Role, nil
}
