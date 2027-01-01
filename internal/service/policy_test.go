package service

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/defs"
	"github.com/ai-workkit/bot-approval/signature"
)

const (
	policyRules   = `{"post_review_comment":{"min_approvals":0}}`
	policyVersion = "a664643c393e7804"
	headSHA       = "0123456789abcdef0123456789abcdef01234567"
)

// policyCheck는 가짜 PolicyChecker다.
type policyCheck struct {
	sha   string
	err   error
	calls int
}

func (p *policyCheck) CheckPolicy(_ context.Context, got approval.Proposal, c signature.Card) (string, error) {
	p.calls++
	if got.Action != approval.PolicyAction || c.Action.Version != policyVersion {
		return "", errors.New("다른 제안")
	}
	return p.sha, p.err
}

func policyFixture(t *testing.T) (*fixture, *policyCheck) {
	t.Helper()
	return policyFixtureFor(t, string(defs.ActionsJSON))
}

// guardPolicyActions는 정책 승인 액션을 bot-guard가 실행하는 것으로 바꾼 정의다. 문서가 폴더로 간다.
func guardPolicyActions(t *testing.T) string {
	t.Helper()
	return swap(t, string(defs.ActionsJSON), `"executor": "publisher"`, `"executor": "guard"`)
}

func policyFixtureFor(t *testing.T, actions string) (*fixture, *policyCheck) {
	t.Helper()
	check := &policyCheck{sha: headSHA}
	return newPolicyFixture(t, actions, func(d *Deps) { d.Policy = check }), check
}

func newPolicyFixture(t *testing.T, actions string, edit func(*Deps)) *fixture {
	t.Helper()
	files, err := load(t, actions, policyRules, usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixtureWith(t, files, keep, edit)
	f.version = policyVersion
	f.params = signature.Params{
		signature.StringParam("pr", "pr:1"), signature.StringParam("head_sha", headSHA),
		signature.StringParam("comments", "comments.json"), signature.StringParam("summary", "요약"),
	}
	f.attachments = []signature.Attachment{{Name: "comments.json", SHA256: strings.Repeat("0", 64), Size: 2}}
	f.put("prop-0001", func(p *approval.Proposal) {
		p.Action, p.Target, p.BoundSHA, p.RequestedBy = approval.PolicyAction, "pr:1", headSHA, "bot:review-bot"
	})
	return f
}

// checkedPolicyFixture는 정책 승인을 NewPolicyChecker로 켠다. signCheck의 답은 규칙을 모두 돌린 통과다.
func checkedPolicyFixture(t *testing.T, edit ...func(*Deps)) (*fixture, *signCheck) {
	t.Helper()
	check := &signCheck{got: SignCheck{Version: policyVersion, CurrentSHA: headSHA,
		Checked: []string{"pr_of_run", "head_sha_current", "paths_changed", "comment_count", "once_per_run"}}}
	f := newPolicyFixture(t, string(defs.ActionsJSON), func(d *Deps) {
		d.Policy = NewPolicyChecker(check, d.Files)
		for _, e := range edit {
			e(d)
		}
	})
	return f, check
}

// 통과가 아닌 답은 모두 서명하지 않고 제안을 열어 둔다. 통과로 바뀌면 다시 접수해 서명한다.
func TestPolicyChecker_SignsOnlyAfterPass(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*signCheck)
		code   int
		body   string
		rule   any // 로그의 sign_rule
	}{
		"첨부 규칙을 못 돌림": {func(s *signCheck) { s.got.Checked = []string{"pr_of_run", "head_sha_current", "once_per_run"} }, 503, "proposal_unavailable", nil},
		"규칙 하나를 빠뜨림":  {func(s *signCheck) { s.got.Checked = s.got.Checked[:4] }, 503, "proposal_unavailable", nil},
		"답이 없거나 오래됨":  {func(s *signCheck) { s.err = errors.New("stale") }, 503, "proposal_unavailable", nil},
		"다른 버전으로 판정":  {func(s *signCheck) { s.got.Version = "fedcba9876543210" }, 503, "proposal_unavailable", nil},
		"지금 커밋을 모름":   {func(s *signCheck) { s.got.CurrentSHA = "" }, 503, "proposal_unavailable", nil},
		"정의에 없는 거부":   {func(s *signCheck) { s.got.Refused = "secret-answer" }, 503, "proposal_unavailable", nil},
		"커밋이 바뀜":      {func(s *signCheck) { s.got.CurrentSHA = movedSHA }, 422, "invalid_proposal", nil},
		"규칙에 어긋남":     {func(s *signCheck) { s.got.Refused = "once_per_run" }, 422, "invalid_proposal", "once_per_run"},
	} {
		t.Run(name, func(t *testing.T) {
			f, check := checkedPolicyFixture(t)
			good := check.got
			tc.change(check)
			code, body := f.propose("prop-0001")
			want(t, code, body, tc.code, errBody(tc.body))
			if got := f.lastLog(); got["sign_rule"] != tc.rule || strings.Contains(f.log.String(), "secret-") {
				t.Fatalf("로그 %v", got)
			}
			if s := f.state("prop-0001"); s.Claimed || len(s.Approvers) != 0 {
				t.Fatalf("상태 %+v", s)
			}
			check.got, check.err = good, nil
			if code, body = f.propose("prop-0001"); code != 200 {
				t.Fatalf("다시 접수 %d %s", code, body)
			}
			if code, body = f.envelope("prop-0001"); code != 200 || check.calls != 2 {
				t.Fatalf("문서 %d %s, 확인 %d번", code, body, check.calls)
			}
		})
	}
}

// 확인하는 동안 기한이 지났거나 서명할 시간이 모자라면 선점하지 않는다. 선점했으면 뒤의 읽기가 시간 제한까지 걸려도 서명을 마친다.
func TestPolicyChecker_ClaimsOnlyWithTimeToSign(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait time.Duration
		f, check := checkedPolicyFixture(t, func(d *Deps) { d.Source = slowSource{d.Source, &wait} })
		const callTimeout = 2 * time.Second // proposalapi의 요청 시간 제한
		after := func(took time.Duration) {
			check.hook = func(context.Context) {
				time.Sleep(took)
				wait, f.detailWait = callTimeout, callTimeout
			}
		}
		after(clickTimeout - policyReserve + time.Millisecond)
		code, body := f.propose("prop-0001")
		want(t, code, body, 503, errBody("proposal_unavailable"))
		if s := f.state("prop-0001"); s.Claimed || len(s.Approvers) != 0 {
			t.Fatalf("상태 %+v", s)
		}
		wait, f.detailWait = 0, 0
		after(clickTimeout - policyReserve - time.Millisecond)
		if code, body = f.propose("prop-0001"); code != 200 {
			t.Fatalf("다시 접수 %d %s\n%s", code, body, f.log)
		}
	})

	f, check := checkedPolicyFixture(t)
	check.hook = func(context.Context) { f.now = t0.Add(2 * time.Hour) }
	code, body := f.propose("prop-0001")
	want(t, code, body, 422, errBody("expired"))
	if s := f.state("prop-0001"); s.Claimed || len(s.Approvers) != 0 {
		t.Fatalf("상태 %+v", s)
	}
}

func TestPolicy_SignsOnIntake(t *testing.T) {
	f, _ := policyFixture(t)
	code, body := f.propose("prop-0001")
	if code != 201 || !strings.Contains(body, `"message":{"text":"정책 승인: post_review_comment","blocks":[]}`) {
		t.Fatalf("접수 %d %s", code, body)
	}
	code, document := f.envelope("prop-0001")
	if code != 200 || f.delivery.count() != 0 {
		t.Fatalf("문서 %d %s, 폴더로 넘긴 문서 %d개", code, document, f.delivery.count())
	}
	var env struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal([]byte(document), &env); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(env.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Action    string   `json:"action"`
		BoundSHA  string   `json:"bound_sha"`
		Approvers []string `json:"approvers"`
		ExpiresAt int64    `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	approver := []string{"policy:post_review_comment@" + policyVersion}
	if doc.Action != approval.PolicyAction || doc.BoundSHA != headSHA || !slices.Equal(doc.Approvers, approver) ||
		doc.ExpiresAt != t0.Add(30*time.Minute).Unix() {
		t.Fatalf("문서 %+v", doc)
	}
	if s := f.state("prop-0001"); !slices.Equal(s.Approvers, approver) || !s.Finished {
		t.Fatalf("상태 %+v", s)
	}
	code, body = f.propose("prop-0001")
	want(t, code, body, 409, errBody("proposal_conflict"))
	if code, again := f.envelope("prop-0001"); code != 200 || again != document {
		t.Fatalf("다시 접수해 문서가 바뀜: %d %s", code, again)
	}
}

// 규칙에 어긋나거나 확인하지 못하면 문서가 나가지 않는다. 확인하지 못한 제안은 다시 접수할 수 있다.
func TestPolicy_RefusesWithoutCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		sha  string
		err  error
		code int
		body string
	}{
		"규칙에 어긋남":   {headSHA, ErrPolicyRefused, 422, "invalid_proposal"},
		"확인하지 못함":   {headSHA, errors.New("down"), 503, "proposal_unavailable"},
		"지금 커밋이 다름": {strings.Repeat("f", 40), nil, 422, "invalid_proposal"},
		"지금 커밋을 모름": {"", nil, 422, "invalid_proposal"},
	} {
		t.Run(name, func(t *testing.T) {
			f, check := policyFixture(t)
			check.sha, check.err = tc.sha, tc.err
			code, body := f.propose("prop-0001")
			want(t, code, body, tc.code, errBody(tc.body))
			if s := f.state("prop-0001"); f.delivery.count() != 0 || len(s.Approvers) != 0 || s.Claimed {
				t.Fatalf("상태 %+v, 문서 %d개", s, f.delivery.count())
			}
			code, body = f.envelope("prop-0001")
			want(t, code, body, 409, errBody("not_signed"))
			check.sha, check.err = headSHA, nil
			if code, body = f.propose("prop-0001"); code != 200 {
				t.Fatalf("다시 접수 %d %s", code, body)
			}
			if code, body = f.envelope("prop-0001"); code != 200 || f.delivery.count() != 0 {
				t.Fatalf("문서 %d %s, 폴더로 넘긴 문서 %d개", code, body, f.delivery.count())
			}
		})
	}
}

func TestPolicy_NeedsBoundSHA(t *testing.T) {
	f, check := policyFixture(t)
	f.put("prop-0001", func(p *approval.Proposal) { p.Action, p.Target = approval.PolicyAction, "pr:1" })
	code, body := f.propose("prop-0001")
	want(t, code, body, 422, errBody("invalid_proposal"))
	if check.calls != 0 || f.delivery.count() != 0 {
		t.Fatalf("확인 %d회, 문서 %d개", check.calls, f.delivery.count())
	}
}

// 정의의 실행기가 bot-guard로 바뀌면 다시 폴더로 간다.
func TestPolicy_DeliveryFailureIsFinal(t *testing.T) {
	f, _ := policyFixtureFor(t, guardPolicyActions(t))
	f.delivery.err = errors.New("disk full")
	for range 2 {
		code, body := f.propose("prop-0001")
		want(t, code, body, 409, errBody("proposal_conflict"))
	}
	if s := f.state("prop-0001"); !s.Claimed || f.delivery.count() != 0 {
		t.Fatalf("상태 %+v", s)
	}
}

func TestPolicy_StoreFailureIsFinal(t *testing.T) {
	f, _ := policyFixture(t)
	f.store.finishSigned = errors.New("disk full")
	for range 2 {
		code, body := f.propose("prop-0001")
		want(t, code, body, 409, errBody("proposal_conflict"))
	}
	if s := f.state("prop-0001"); !s.Claimed || f.delivery.count() != 0 {
		t.Fatalf("상태 %+v", s)
	}
}

func TestPolicy_HumanClickIsRefused(t *testing.T) {
	f, check := policyFixture(t)
	check.err = errors.New("down")
	f.propose("prop-0001")
	value := f.state("prop-0001").CardSHA256 + ":prop-0001"
	for _, action := range []string{"approval.approve", "approval.reject"} {
		code, body := f.press(alice, action, value)
		if code != 200 || !strings.Contains(body, `"outcome":"refused"`) {
			t.Fatalf("%s: %d %s", action, code, body)
		}
	}
	if s := f.state("prop-0001"); len(s.Approvers) != 0 || s.Rejected || f.delivery.count() != 0 || len(f.roles.asked) != 0 {
		t.Fatalf("상태 %+v", s)
	}
}

// 확인할 곳이 없으면 시작하지 않는다.
func TestNew_PolicyNeedsChecker(t *testing.T) {
	files, err := load(t, string(defs.ActionsJSON), policyRules, usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	deps := f.deps
	deps.Files = files
	if _, err := New(deps); err == nil || !strings.Contains(err.Error(), "PolicyChecker") {
		t.Fatalf("받음: %v", err)
	}
}

// 다른 액션은 정의나 규칙 파일이 승인 0을 적어도 켜지지 않는다.
func TestPolicy_OtherActionsCannotUseZeroApprovals(t *testing.T) {
	seen := map[string]bool{}
	for _, tc := range pinned {
		if tc.action == approval.PolicyAction || seen[tc.action] {
			continue
		}
		seen[tc.action] = true
		rules := marshal(t, map[string]Rule{tc.action: {SkipSignRules: tc.signRules != ""}})
		if _, err := load(t, string(defs.ActionsJSON), rules, usersJSON); err == nil {
			t.Errorf("%s: 규칙 파일의 min_approvals 0을 받음", tc.action)
		}
		s := Submission{RoleScope: scopeGlobal, Distinct: true, SelfApproval: "forbid", BindSHA: "repo_head", ExpiresIn: 60}
		if err := s.check(tc.action, riskLow); err == nil {
			t.Errorf("%s: 정의의 approvals 0을 받음", tc.action)
		}
	}
	if len(seen) < 10 {
		t.Fatalf("본 액션 %d개", len(seen))
	}
}

// 한 버전이라도 사람 승인을 요구하면 정책 승인으로 켜지 않는다.
func TestPolicy_MixedVersionsAreRefused(t *testing.T) {
	version := func(v string, approvals int) definition {
		return definition{card: signature.ActionDef{Action: approval.PolicyAction, Version: v}, submission: Submission{Approvals: approvals}}
	}
	for _, ds := range [][]definition{{version("a", 0), version("b", 1)}, {version("a", 1), version("b", 0)}} {
		for n := range 2 {
			if err := checkRules(map[string]Rule{approval.PolicyAction: {MinApprovals: n}}, ds); err == nil {
				t.Errorf("min_approvals %d를 받음", n)
			}
		}
	}
}

func TestPolicy_DefinitionConditions(t *testing.T) {
	ok := Submission{RoleScope: scopeGlobal, Distinct: true, SelfApproval: "forbid", BindSHA: "repo_head", ExpiresIn: 60}
	if err := ok.check(approval.PolicyAction, riskLow); err != nil {
		t.Fatal(err)
	}
	if err := ok.check(approval.PolicyAction, "medium"); err == nil {
		t.Error("risk medium을 받음")
	}
	ok.BindSHA = bindNone
	if err := ok.check(approval.PolicyAction, riskLow); err == nil {
		t.Error("커밋에 묶지 않는 정의를 받음")
	}
}
