package approval

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// PolicyAction은 사람 클릭 없이 승인할 수 있는 유일한 액션이다. 설정으로 늘리지 않는다.
	PolicyAction = "post_review_comment"
	// PolicyPrefix로 시작하는 승인자는 사람이 아니라 정책이다.
	PolicyPrefix = "policy:"
)

// PolicyIssuer는 정책 승인 문서를 만든다. rec은 선점 직후의 상태이고 사람 승인자가 없다.
type PolicyIssuer interface {
	IssuePolicy(rec Record, now time.Time) ([]byte, error)
}

// ApprovePolicy는 사람 클릭 없이 제안을 승인하고 승인 문서를 발급한다. approver는 `policy:<action>@<version>`,
// currentSHA는 부르기 직전에 다시 읽은 대상 커밋이다. 정의의 서명 직전 규칙은 부르는 쪽이 먼저 확인한다.
//
// 기한, 커밋, 카드, 거절, 선점은 사람 승인과 같은 검사를 거친다. 커밋에 묶이지 않은 제안은 받지 않는다.
// 정책 승인자도 저장소에 남고 선점은 한 번뿐이다.
func (g *Gate) ApprovePolicy(ctx context.Context, id, approver, currentSHA, cardSHA256 string) (Result, error) {
	issuer, ok := g.getIssuer().(PolicyIssuer)
	if !ok {
		return Result{}, errors.New("정책 승인 문서를 만들 발급기가 없음")
	}
	rec, err := g.store.Get(ctx, id)
	if err != nil {
		return Result{}, err
	}
	p := rec.Proposal
	res := Result{Approvals: len(rec.Approvers), Required: p.Required}
	refuse := func(err error) (Result, error) {
		g.refuse(ctx, p, approver, res.Approvals, err)
		return res, err
	}
	if err := g.blocked(rec, approver, currentSHA, cardSHA256); err != nil {
		return refuse(err)
	}
	h, ok := g.handler(p.Action)
	switch {
	case !ok:
		return refuse(fmt.Errorf("%w: %s", ErrUnknownAction, p.Action))
	case p.Action != PolicyAction || !h.Policy || !strings.HasPrefix(approver, PolicyPrefix+PolicyAction+"@"):
		return refuse(fmt.Errorf("%w: 정책 승인 대상이 아님", ErrNotAllowed))
	case p.Required != 1 || len(rec.Approvers) > 0:
		return refuse(fmt.Errorf("%w: 사람 승인이 필요한 제안", ErrNotAllowed))
	case p.BoundSHA == "":
		return refuse(fmt.Errorf("%w: 커밋에 묶이지 않은 제안", ErrSHAMismatch))
	}
	return g.approve(ctx, h, p, approver, "", res, func(rec Record, now time.Time) ([]byte, error) {
		if len(rec.Approvers) != 1 || rec.Approvers[0] != approver {
			return nil, fmt.Errorf("%w: 정책 승인에 다른 승인자가 섞임", ErrNotAllowed)
		}
		rec.Approvers, rec.Roles = nil, nil
		return issuer.IssuePolicy(rec, now)
	})
}
