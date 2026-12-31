package service

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/signature"
)

const (
	actionAPIVersion = "action_type.v1"
	riskHigh         = "high"
	riskLow          = "low"
	highRiskMinimum  = 2
	maxApprovals     = 16 // 승인 문서의 승인자 상한
	maxExpiresIn     = 86400

	scopeGlobal      = "global"
	scopeTargetOwner = "target_owner"
	bindNone         = "none"

	executorGuard     = "guard"     // bot-guard. 승인 문서를 폴더로 받는다
	executorPublisher = "publisher" // bot-runtime의 게시기. 승인 문서를 API로 읽어 간다
)

// Submission은 정의에 적힌 승인 조건이다.
type Submission struct {
	Approvals     int      `json:"approvals"`
	ApproverRoles []string `json:"approver_roles"`
	RoleScope     string   `json:"role_scope"`
	Distinct      bool     `json:"distinct"`
	SelfApproval  string   `json:"self_approval"`
	BindSHA       string   `json:"bind_sha"`
	ExpiresIn     int64    `json:"expires_in"` // 초
}

// policy는 사람 대신 정책이 승인하는 액션인지다.
func (s Submission) policy() bool { return s.Approvals == 0 }

// check는 게이트가 지킬 수 없는 조건을 거부한다. 게이트는 같은 사람의 두 번째 승인과 자기 승인을 늘 막으므로
// distinct와 self_approval이 다른 값인 정의는 뜻대로 돌지 않는다.
func (s Submission) check(action, risk string) error {
	switch {
	case s.Approvals < 0 || s.Approvals > maxApprovals:
		return fmt.Errorf("approvals는 0~%d", maxApprovals)
	case s.policy() && action != approval.PolicyAction:
		return errors.New("approvals 0은 " + approval.PolicyAction + "만 쓸 수 있음")
	case s.policy() && (risk != riskLow || s.BindSHA == bindNone):
		return errors.New("approvals 0은 risk low이고 bind_sha가 있어야 함")
	case risk == riskHigh && s.Approvals < highRiskMinimum:
		return fmt.Errorf("risk high라 approvals가 %d 이상이어야 함", highRiskMinimum)
	case s.policy() != (len(s.ApproverRoles) == 0) || slices.Contains(s.ApproverRoles, ""):
		return errors.New("approver_roles가 approvals와 맞지 않음")
	case s.RoleScope != scopeGlobal && s.RoleScope != scopeTargetOwner:
		return errors.New("모르는 role_scope")
	case !s.Distinct:
		return errors.New("distinct는 true만 지원함")
	case s.SelfApproval != "forbid":
		return errors.New("self_approval은 forbid만 지원함")
	case s.BindSHA != bindNone && s.BindSHA != "repo_head" && s.BindSHA != "config_head":
		return errors.New("모르는 bind_sha")
	case s.ExpiresIn < 1 || s.ExpiresIn > maxExpiresIn:
		return fmt.Errorf("expires_in은 1~%d", maxExpiresIn)
	}
	return nil
}

// definition은 정의 하나에서 게이트가 쓰는 값이다.
type definition struct {
	card       signature.ActionDef
	submission Submission
	signRules  []string // stages에 sign이 있는 규칙의 ID
	executor   string
}

// definitionFile은 action_type.v1 정의다. 아는 최상위 필드를 모두 적어 새 필드가 조용히 무시되지 않게 한다.
type definitionFile struct {
	APIVersion  string     `json:"api_version"`
	ID          string     `json:"id"`
	Version     string     `json:"version"`
	Description string     `json:"description"`
	Risk        string     `json:"risk"`
	Executor    string     `json:"executor"`
	Submission  Submission `json:"submission"`
	Parameters  []struct {
		Name string         `json:"name"`
		Type string         `json:"type"`
		Rest jsontext.Value `json:",embed"`
	} `json:"parameters"`
	Validation []struct {
		ID     string         `json:"id"`
		Stages []string       `json:"stages"`
		Rest   jsontext.Value `json:",embed"`
	} `json:"validation"`
	Revert struct {
		Kind   string `json:"kind"`
		Action string `json:"action"`
	} `json:"revert"`

	// 승인 조건도 카드의 값도 아니어서 읽지 않는다.
	OwnerTeam     jsontext.Value `json:"owner_team"`
	Target        jsontext.Value `json:"target"`
	Proposers     jsontext.Value `json:"proposers"`
	Effect        jsontext.Value `json:"effect"`
	OntologyEdits jsontext.Value `json:"ontology_edits"`
	Limits        jsontext.Value `json:"limits"`
	Audit         jsontext.Value `json:"audit"`
}

// loadDefinitions는 defs/actions.json을 읽는다. 하나라도 틀리면 전체를 거부한다.
func loadDefinitions(data []byte) ([]definition, error) {
	var files []definitionFile
	if err := json.Unmarshal(data, &files, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("액션 정의가 없음")
	}
	out := make([]definition, len(files))
	cards := make([]signature.ActionDef, len(files))
	for i, f := range files {
		if f.APIVersion != actionAPIVersion {
			return nil, fmt.Errorf("%q의 api_version이 %s가 아님", f.ID, actionAPIVersion)
		}
		if err := f.Submission.check(f.ID, f.Risk); err != nil {
			return nil, fmt.Errorf("%q의 %w", f.ID, err)
		}
		if f.Executor != executorGuard && f.Executor != executorPublisher {
			return nil, fmt.Errorf("%q의 executor %q를 모름", f.ID, f.Executor)
		}
		d := definition{submission: f.Submission, executor: f.Executor, card: signature.ActionDef{
			Action: f.ID, Version: f.Version, Description: f.Description, Risk: f.Risk,
			RevertKind: f.Revert.Kind, RevertAction: f.Revert.Action,
		}}
		for _, p := range f.Parameters {
			d.card.Params = append(d.card.Params, signature.ParamDef{Name: p.Name, Type: p.Type})
		}
		for _, v := range f.Validation {
			if slices.Contains(v.Stages, "sign") {
				d.signRules = append(d.signRules, v.ID)
			}
		}
		out[i], cards[i] = d, d.card
	}
	if _, err := signature.NewActionDefs(cards...); err != nil {
		return nil, err
	}
	return out, nil
}
