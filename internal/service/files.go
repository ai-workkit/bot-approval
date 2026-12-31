package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/signature"
)

const personPrefix = "person:"

// Rule은 켤 액션 하나의 설정이다. 정의의 승인 조건을 조일 수만 있다.
type Rule struct {
	MinApprovals int      `json:"min_approvals"` // 정의의 approvals 이상
	Approvers    []string `json:"approvers"`
	// SkipSignRules는 정의의 sign 단계 규칙을 돌리지 않고 승인받는다는 표시다. 규칙이 있는 액션은 이 표시 없이 켜지지 않는다.
	SkipSignRules bool `json:"skip_sign_rules"`
}

// Files는 정의와 설정 파일을 검사한 결과다. 규칙 파일에 없는 액션의 정의는 담지 않는다.
type Files struct {
	Actions     signature.ActionDefs
	Rules       map[string]Rule   // 액션 이름 → 설정
	Users       map[string]string // <팀 ID>/<사용자 ID> → 사람 ID
	Owners      Owners
	submissions map[actionVersion]Submission
}

type actionVersion struct{ action, version string }

// Submission은 켜진 액션의 (action, version)에 정의된 승인 조건이다.
func (f Files) Submission(action, version string) (Submission, bool) {
	s, ok := f.submissions[actionVersion{action, version}]
	return s, ok
}

// readJSON은 모르는 필드와 중복 키를 거부하고 읽는다.
func readJSON(path string, out any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// checkPerson은 id가 person:<id> 모양이고 승인 문서의 승인자 규칙에 맞는지 본다.
func checkPerson(id string) error {
	if !strings.HasPrefix(id, personPrefix) || len(id) == len(personPrefix) {
		return fmt.Errorf("%q는 %s<id>여야 함", id, personPrefix)
	}
	if err := signature.CheckApproverName(id); err != nil {
		return fmt.Errorf("%q: %w", id, err)
	}
	return nil
}

// LoadFiles는 정의(defs/actions.json의 내용)와 규칙, 사용자, 소유 팀 파일을 읽고 서로 맞는지 검사한다.
// 소유 팀 파일은 소유 팀이 승인하는 액션을 켜지 않을 때만 비울 수 있다.
func LoadFiles(actions []byte, rulesPath, usersPath, ownersPath string) (Files, error) {
	defs, err := loadDefinitions(actions)
	if err != nil {
		return Files{}, fmt.Errorf("액션 정의: %w", err)
	}
	f := Files{submissions: map[actionVersion]Submission{}}
	if err := readJSON(rulesPath, &f.Rules); err != nil {
		return Files{}, err
	}
	if err := checkRules(f.Rules, defs); err != nil {
		return Files{}, fmt.Errorf("%s: %w", rulesPath, err)
	}
	var enabled []signature.ActionDef
	for _, d := range defs {
		if _, ok := f.Rules[d.card.Action]; ok {
			enabled = append(enabled, d.card)
			f.submissions[actionVersion{d.card.Action, d.card.Version}] = d.submission
		}
	}
	if f.Actions, err = signature.NewActionDefs(enabled...); err != nil {
		return Files{}, err
	}
	if err := readJSON(usersPath, &f.Users); err != nil {
		return Files{}, err
	}
	for slackID, person := range f.Users {
		if err := checkPerson(person); err != nil {
			return Files{}, fmt.Errorf("%s: %q의 값 %w", usersPath, slackID, err)
		}
	}
	if f.Owners, err = loadOwners(ownersPath, f.submissions); err != nil {
		return Files{}, err
	}
	return f, nil
}

func checkRules(rules map[string]Rule, defs []definition) error {
	if len(rules) == 0 {
		return errors.New("켤 액션이 없음")
	}
	for action, r := range rules {
		var (
			approvals int
			signRules []string
			known     bool
		)
		for _, d := range defs { // 고정한 버전이 여럿이면 가장 엄한 조건
			if d.card.Action != action {
				continue
			}
			if d.submission.Approvals == 0 {
				return fmt.Errorf("%q는 사람 승인이 없는 액션이라 켤 수 없음", action)
			}
			known, approvals = true, max(approvals, d.submission.Approvals)
			signRules = append(signRules, d.signRules...)
		}
		switch {
		case !known:
			return fmt.Errorf("정의에 없는 %q의 규칙", action)
		case r.MinApprovals < approvals || r.MinApprovals > maxApprovals:
			return fmt.Errorf("%q의 min_approvals는 정의의 approvals부터라 %d~%d", action, approvals, maxApprovals)
		case len(r.Approvers) < r.MinApprovals:
			return fmt.Errorf("%q의 approvers가 min_approvals보다 적음", action)
		case len(signRules) > 0 && !r.SkipSignRules:
			return fmt.Errorf("%q의 sign 단계 규칙 %q를 돌리는 코드가 없음. 규칙 없이 승인받으려면 skip_sign_rules를 적음", action, signRules)
		case len(signRules) == 0 && r.SkipSignRules:
			return fmt.Errorf("%q에는 skip_sign_rules로 건너뛸 규칙이 없음", action)
		}
		for i, who := range r.Approvers {
			if err := checkPerson(who); err != nil {
				return fmt.Errorf("%q의 approvers %w", action, err)
			}
			if slices.Contains(r.Approvers[:i], who) {
				return fmt.Errorf("%q의 approvers에 %q가 두 번 있음", action, who)
			}
		}
	}
	return nil
}

// fileRoles는 규칙 파일의 명단으로 승인 권한을 판단한다.
type fileRoles map[string]Rule

func (f fileRoles) CheckApprover(_ context.Context, p approval.Proposal, approver string) error {
	if !slices.Contains(f[p.Action].Approvers, approver) {
		return approval.ErrNotAllowed
	}
	return nil
}

// OrderParams는 src의 인자를 액션 정의의 파라미터 순서로 다시 놓는다. 원본이 JSON 객체의 순서를
// 지키지 않아도 승인 문서의 키 순서가 정의와 같다. 정의에 없는 이름은 뒤에 남겨 카드 생성이 거부하게 한다.
func (f Files) OrderParams(src signature.ActionSource) signature.ActionSource {
	return func(rec approval.Record) (signature.ActionDetail, error) {
		d, err := src(rec)
		if err != nil {
			return d, err
		}
		def, ok := f.Actions.Get(rec.Proposal.Action, d.TypeVersion)
		if !ok {
			return d, nil // 정의가 없으면 서명자가 거부한다
		}
		rank := func(p signature.Param) int {
			i := slices.IndexFunc(def.Params, func(pd signature.ParamDef) bool { return pd.Name == p.Name() })
			if i < 0 {
				return len(def.Params)
			}
			return i
		}
		d.Params = slices.Clone(d.Params)
		slices.SortStableFunc(d.Params, func(a, b signature.Param) int { return rank(a) - rank(b) })
		return d, nil
	}
}
