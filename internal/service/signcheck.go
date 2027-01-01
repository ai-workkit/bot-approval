package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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

// signReserve는 확인을 마쳤을 때 클릭의 기한까지 남아 있어야 하는 시간이다. 선점한 뒤에 제안과 인자를 다시 읽는
// 호출이 둘이고 하나에 2초까지 걸린다. 나머지는 서명한 결과의 저장과 전달에 쓴다. 이보다 적게 남기고 선점하면
// 서명하지 못한 제안이 끝나 버린다.
const signReserve = 5 * time.Second

// ruleRefusal은 sign 단계 규칙에 어긋났다는 오류다. id는 고정한 정의에 있는 규칙의 ID라 로그에 남겨도 된다.
type ruleRefusal struct{ id string }

func (r ruleRefusal) Error() string { return approval.ErrSignRule.Error() + ": " + r.id }
func (r ruleRefusal) Unwrap() error { return approval.ErrSignRule }

// refusedRule은 err가 sign 단계 규칙에 어긋났다는 오류일 때 그 규칙의 ID다. 아니면 빈 값이다.
func refusedRule(err error) string {
	rule, _ := errors.AsType[ruleRefusal](err)
	return rule.id
}

// signJudge는 SignChecker의 답이 카드의 정의를 빠짐없이 판정한 것인지 본다. 사람 승인과 정책 승인이 함께 쓴다.
type signJudge struct {
	checker SignChecker
	files   Files
}

// signRecheck는 사람 승인의 Recheck다. 승인자가 본 카드로 판정한다.
type signRecheck struct {
	signJudge
	card func(approval.Proposal) (signature.Card, error)
}

func (r signRecheck) check(ctx context.Context, p approval.Proposal) (currentSHA string, err error) {
	c, err := r.card(p)
	if err != nil {
		return "", err
	}
	return r.judge(ctx, p, c, signReserve)
}

// judge는 통과했을 때만 지금 커밋을 돌려준다. 마쳤을 때 ctx의 기한까지 reserve가 남아 있어야 한다.
func (r signJudge) judge(ctx context.Context, p approval.Proposal, c signature.Card, reserve time.Duration) (currentSHA string, err error) {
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
		return "", ruleRefusal{got.Refused}
	}
	for _, id := range rules {
		if !slices.Contains(got.Checked, id) {
			return "", fmt.Errorf("sign 단계 규칙 %q를 돌리지 않음", id)
		}
	}
	if sub.BindSHA != bindNone && got.CurrentSHA == "" {
		return "", errors.New("대상의 지금 커밋이 없음")
	}
	if end, ok := ctx.Deadline(); ok && time.Until(end) < reserve {
		return "", errors.New("확인이 늦어 서명할 시간이 모자람")
	}
	return got.CurrentSHA, nil
}
