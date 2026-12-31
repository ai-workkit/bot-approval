package service

import (
	"context"
	"encoding/json/v2"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/defs"
	"github.com/ai-workkit/bot-approval/signature"
)

// pinned는 defs/actions.json의 정의마다 게이트가 읽어야 하는 승인 조건이다. 정의를 더하거나 바꾸면 이 표도 고친다.
var pinned = []struct {
	action, version string
	approvals       int
	role, scope     string
	bind            string
	expiresIn       int64
	signRules       string
	click           string // 역할이 있는 사람이 눌렀을 때의 거부 코드. 비면 받음
}{
	{"block_ip", "ab81c8a3d1eec975", 2, "security-approver", "global", "none", 1800, "public_only,max_width,not_allowlisted,no_active_overlap", ""},
	{"close_issue", "4f39ec8b744ccb03", 1, "member", "target_owner", "none", 86400, "", ""},
	{"create_issue", "6aa4853a8d67f1db", 1, "member", "target_owner", "none", 86400, "container_allowed,no_open_duplicate,no_customer_data", ""},
	{"dismiss_review_comment", "1eaf00b1826a0550", 1, "member", "target_owner", "none", 86400, "", "owner_unknown"},
	{"dismiss_review_comment", "e2dcb7b972a77f8c", 1, "member", "target_owner", "none", 86400, "review_of_pr", "owner_unknown"},
	{"mute_alert", "41ebe215fcd35f36", 1, "oncall", "target_owner", "none", 3600, "single_alert,slo_needs_incident,active_mutes", "owner_unknown"},
	{"mute_alert", "d0fba6d3dcb440c4", 1, "oncall", "target_owner", "none", 3600, "single_alert,slo_needs_incident,active_mutes", "owner_unknown"},
	{"open_pr", "a1650f9d1a11a2b2", 1, "member", "target_owner", "repo_head", 86400, "repo_allowed", ""},
	{"post_review_comment", "a664643c393e7804", 0, "", "global", "repo_head", 1800, "pr_of_run,head_sha_current,paths_changed,comment_count,once_per_run", ""},
	{"promote_deploy", "8656ea2b88206f7f", 2, "release-approver", "target_owner", "config_head", 7200, "check_passed,running_in_source,no_open_incident,outside_freeze", ""},
	{"rollback_deploy", "253a0d6b2ac8e359", 1, "release-approver", "target_owner", "config_head", 7200, "deployed_before", ""},
	{"unblock_ip", "a85fe978a9feedc4", 1, "security-approver", "global", "none", 1800, "", ""},
	{"unmute_alert", "096bbde2c5bc3eec", 1, "oncall", "target_owner", "none", 3600, "mute_of_alert", "owner_unknown"},
	{"unmute_alert", "561771edf39ae4f2", 1, "oncall", "target_owner", "none", 3600, "", "owner_unknown"},
}

func TestDefinitions_Pinned(t *testing.T) {
	got, err := loadDefinitions(defs.ActionsJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(pinned) {
		t.Fatalf("정의 %d개, 표 %d개", len(got), len(pinned))
	}
	for i, tc := range pinned {
		want := Submission{
			Approvals: tc.approvals, ApproverRoles: []string{tc.role}, RoleScope: tc.scope, Distinct: true,
			SelfApproval: "forbid", BindSHA: tc.bind, ExpiresIn: tc.expiresIn,
		}
		if tc.role == "" {
			want.ApproverRoles = []string{}
		}
		d := got[i]
		if d.card.Action != tc.action || d.card.Version != tc.version || !reflect.DeepEqual(d.submission, want) ||
			strings.Join(d.signRules, ",") != tc.signRules {
			t.Errorf("%s@%s: %+v, 원하는 값 %+v %s", tc.action, tc.version, d, want, tc.signRules)
		}
	}
}

// pinnedFiles는 고정한 정의에서 사람이 승인하는 액션을 모두 정의의 승인 수로 켠다.
func pinnedFiles(t *testing.T) Files {
	t.Helper()
	rules := map[string]Rule{}
	for _, tc := range pinned {
		if tc.approvals == 0 {
			continue
		}
		r := rules[tc.action]
		r.MinApprovals = tc.approvals
		r.SkipSignRules = r.SkipSignRules || tc.signRules != ""
		rules[tc.action] = r
	}
	f, err := load(t, string(defs.ActionsJSON), marshal(t, rules), usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// 정의의 승인 수, 기한, 소유 팀, 커밋 묶기가 접수와 클릭에 그대로 걸린다.
func TestDefinitions_DecideApproval(t *testing.T) {
	files := pinnedFiles(t)
	for _, tc := range pinned {
		if tc.approvals == 0 {
			continue
		}
		t.Run(tc.action+"@"+tc.version, func(t *testing.T) {
			f := newFixtureWith(t, files, func(d *Deps) {
				d.Issues = issueMap{"issue:1": {Tracker: "github", Repo: "ai-workkit/bot-guard"}}
			})
			f.version = tc.version
			target := "target-1"
			f.params = nil
			switch tc.action {
			case "create_issue":
				target, f.params = "ai-workkit/bot-guard", issueParams("github", "ai-workkit/bot-guard")
			case "close_issue":
				target, f.params = "issue:1", signature.Params{signature.StringParam("issue", "issue:1")}
			}
			put := func(sha string) {
				f.put("prop-0001", func(p *approval.Proposal) {
					p.Action, p.Target, p.BoundSHA, p.ExpiresAt = tc.action, target, sha, t0.Add(48*time.Hour)
				})
			}
			put(strings.Repeat("a", 40))
			code, body := f.propose("prop-0001")
			want(t, code, body, 422, errBody("bound_sha_unsupported"))
			put("")
			code, body = f.propose("prop-0001")
			if tc.bind != "none" {
				want(t, code, body, 422, errBody("invalid_proposal"))
				return
			}
			if code != 201 {
				t.Fatalf("접수 %d %s", code, body)
			}
			s := f.state("prop-0001")
			if s.Required != tc.approvals || !s.ExpiresAt.Equal(t0.Add(time.Duration(tc.expiresIn)*time.Second)) {
				t.Fatalf("승인 수 %d, 기한 %s", s.Required, s.ExpiresAt)
			}
			code, body = f.approve(alice, s.CardSHA256+":prop-0001")
			team := ""
			if tc.scope == "target_owner" {
				team = "team:devex"
			}
			if asked := "person:alice " + tc.role + " " + team; tc.click == "" && !slices.Equal(f.roles.asked, []string{asked}) {
				t.Fatalf("물어본 역할 %q, 원하는 값 %q", f.roles.asked, asked)
			}
			switch {
			case tc.click != "":
				want(t, code, body, 200, outcome("refused", tc.click, 0, tc.approvals))
			case tc.approvals == 1:
				want(t, code, body, 200, outcome("signed", "", 1, 1))
			default:
				want(t, code, body, 200, outcome("recorded", "", 1, tc.approvals))
			}
		})
	}
}

func TestDefinitions_RejectsUnsupportedConditions(t *testing.T) {
	if _, err := loadDefinitions([]byte(actionsJSON)); err != nil {
		t.Fatal(err)
	}
	for name, swaps := range map[string][2]string{
		"다른 판":               {`action_type.v1`, `action_type.v2`},
		"승인 수가 음수":           {`"approvals":1`, `"approvals":-1`},
		"승인 수 17":            {`"approvals":1`, `"approvals":17`},
		"다른 액션의 승인 수 0":      {`"approvals":1,"approver_roles":["member"]`, `"approvals":0,"approver_roles":[]`},
		"승인 수 없음":            {`"approvals":1,`, ``},
		"risk high에 1인":      {`"approvals":2`, `"approvals":1`},
		"역할 없음":              {`["member"]`, `[]`},
		"빈 역할":               {`["member"]`, `[""]`},
		"모르는 role_scope":     {`"target_owner"`, `"any"`},
		"distinct 거짓":        {`"distinct":true`, `"distinct":false`},
		"자기 승인 허용":           {`"self_approval":"forbid"`, `"self_approval":"allow"`},
		"모르는 bind_sha":       {`"bind_sha":"none"`, `"bind_sha":"tag"`},
		"기한 없음":              {`,"expires_in":86400`, ``},
		"기한이 하루를 넘음":         {`86400`, `86401`},
		"submission의 모르는 필드": {`"approvals":1`, `"quorum":1,"approvals":1`},
		"켜지 않은 액션의 카드 정의 오류": {`"kind":"expiry"`, `"kind":"unknown"`},
		"같은 버전이 두 번":         {`"id":"block_ip"`, `"id":"create_issue"`},
	} {
		if _, err := loadDefinitions([]byte(swap(t, actionsJSON, swaps[0], swaps[1]))); err == nil {
			t.Errorf("%s: 받음", name)
		}
	}
}

// 규칙 파일은 정의의 승인 조건을 조일 수만 있고, 적지 않은 액션은 꺼져 있다.
func TestRules_OnlyTightenDefinition(t *testing.T) {
	rule := func(action string, n int, skip bool) string {
		return marshal(t, map[string]Rule{action: {MinApprovals: n, SkipSignRules: skip}})
	}
	for _, tc := range []struct {
		name, rules string
		want        string // 오류에 있어야 할 글. 비면 받음
	}{
		{"정의와 같은 승인 수", rule("unblock_ip", 1, false), ""},
		{"정의보다 많은 승인 수", rule("unblock_ip", 3, false), ""},
		{"정의보다 적은 승인 수", rule("promote_deploy", 1, true), "min_approvals"},
		{"돌리지 못하는 sign 규칙", rule("block_ip", 2, false), "not_allowlisted"},
		{"한 버전에만 있는 sign 규칙", rule("unmute_alert", 1, false), "mute_of_alert"},
		{"sign 규칙을 건너뛴다고 적음", rule("block_ip", 2, true), ""},
		{"건너뛸 규칙이 없음", rule("close_issue", 1, true), "skip_sign_rules"},
		{"사람 승인이 없는 액션에 승인 수를 적음", rule("post_review_comment", 1, false), "사람 승인이 없는"},
		{"사람 승인이 없는 액션의 규칙 건너뛰기", rule("post_review_comment", 0, true), "skip_sign_rules"},
		{"사람 승인이 없는 액션", rule("post_review_comment", 0, false), ""},
		{"켠 액션 없음", `{}`, "켤 액션"},
	} {
		_, err := load(t, string(defs.ActionsJSON), tc.rules, usersJSON)
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, 원하는 글 %q", tc.name, err, tc.want)
		}
	}
}

func TestProposals_ActionWithoutRuleIsOff(t *testing.T) {
	files, err := load(t, actionsJSON, `{"block_ip":{"min_approvals":2}}`, usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixtureWith(t, files)
	code, body := f.propose("prop-0001")
	want(t, code, body, 422, errBody("unknown_action"))
}

func TestProposals_KeepsShorterExpiry(t *testing.T) {
	f := newFixture(t)
	f.cardOf("prop-0001")
	if s := f.state("prop-0001"); !s.ExpiresAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("기한 %s", s.ExpiresAt)
	}
}

// lateStore는 첫 조회 때만 제안을 못 본다. 같은 접수 둘이 겹친 때다.
type lateStore struct {
	approval.StateStore
	missed bool
}

func (l *lateStore) Get(ctx context.Context, id string) (approval.State, error) {
	if !l.missed {
		l.missed = true
		return approval.State{}, approval.ErrUnknownProposal
	}
	return l.StateStore.Get(ctx, id)
}

// 겹친 접수 둘의 시각이 달라도 저장한 기한으로 같은 카드를 돌려준다.
func TestProposals_ConcurrentIntakeReturnsStoredExpiry(t *testing.T) {
	late := &lateStore{missed: true}
	f := newFixture(t, func(d *Deps) { late.StateStore, d.States = d.States, late })
	f.put("prop-0001", func(p *approval.Proposal) { p.ExpiresAt = t0.Add(48 * time.Hour) })
	_, first := f.propose("prop-0001")
	f.now, late.missed = t0.Add(time.Minute), false
	code, body := f.propose("prop-0001")
	want(t, code, body, 200, first)
}

func TestFiles_KeepsOnlyEnabledDefinitions(t *testing.T) {
	f, err := load(t, string(defs.ActionsJSON), `{"unblock_ip":{"min_approvals":1}}`, usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Collect(maps.Keys(f.submissions)); !slices.Equal(got, []actionVersion{{"unblock_ip", "a85fe978a9feedc4"}}) {
		t.Fatalf("승인 조건 %v", got)
	}
	if _, ok := f.Actions.Get("block_ip", "ab81c8a3d1eec975"); ok {
		t.Fatal("켜지 않은 액션의 카드를 만들 수 있음")
	}
}
