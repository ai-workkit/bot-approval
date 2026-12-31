package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/signature"
)

// SignCheck는 제안 하나를 지금 다시 판정한 결과다.
type SignCheck struct {
	Version    string   // 판정에 쓴 액션 정의의 버전
	Checked    []string // 돌린 규칙의 ID
	Refused    string   // 어긋난 규칙의 ID. 없으면 빈 값
	CurrentSHA string   // 대상의 지금 커밋. 묶을 커밋이 없는 액션이면 빈 값
}

// SignChecker는 부를 때마다 제안의 sign 단계 규칙을 다시 돌리고 대상의 지금 커밋을 읽는다. 하나라도 하지 못하면 오류다.
type SignChecker interface {
	CheckSign(ctx context.Context, proposalID string) (SignCheck, error)
}

// signRecheck는 SignChecker의 답이 승인자가 본 카드의 정의를 빠짐없이 판정한 것인지 본다.
type signRecheck struct {
	checker SignChecker
	card    func(approval.Proposal) (signature.Card, error)
	files   Files
}

func (r signRecheck) check(ctx context.Context, p approval.Proposal) (currentSHA string, err error) {
	c, err := r.card(p)
	if err != nil {
		return "", err
	}
	version := c.Action.Version
	sub, ok := r.files.Submission(p.Action, version)
	if !ok {
		return "", fmt.Errorf("%w: %q 버전 %q의 승인 조건 없음", signature.ErrActionDef, p.Action, version)
	}
	got, err := r.checker.CheckSign(ctx, p.ID)
	if err != nil {
		return "", err
	}
	rules := r.files.signRules[actionVersion{p.Action, version}]
	if got.Version != version {
		return "", errors.New("다른 버전의 정의로 판정함")
	}
	if got.Refused != "" {
		if !slices.Contains(rules, got.Refused) {
			return "", errors.New("정의의 sign 단계에 없는 규칙으로 거부함")
		}
		return "", fmt.Errorf("%w: %s", approval.ErrSignRule, got.Refused)
	}
	for _, id := range rules {
		if !slices.Contains(got.Checked, id) {
			return "", fmt.Errorf("sign 단계 규칙 %q를 돌리지 않음", id)
		}
	}
	if sub.BindSHA != bindNone && got.CurrentSHA == "" {
		return "", errors.New("대상의 지금 커밋이 없음")
	}
	return got.CurrentSHA, nil
}
