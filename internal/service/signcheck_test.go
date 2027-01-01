package service

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/defs"
	"github.com/ai-workkit/bot-approval/signature"
)

const (
	movedSHA   = "fedcba9876543210fedcba9876543210fedcba98"
	checkRule1 = "container_allowed"
	checkRule2 = "no_open_duplicate"
)

// signCheck는 가짜 SignChecker다.
type signCheck struct {
	got   SignCheck
	err   error
	calls int
	hook  func(ctx context.Context) // 답하기 전에 부른다
}

func (s *signCheck) CheckSign(ctx context.Context, id string) (SignCheck, error) {
	s.calls++
	if s.hook != nil {
		s.hook(ctx)
	}
	if id != "prop-0001" {
		return SignCheck{}, errors.New("다른 제안")
	}
	return s.got, s.err
}

// boundFixture는 저장소 커밋에 묶이고 sign 규칙이 둘인 create_issue를 승인 2명으로 켠다.
func boundFixture(t *testing.T, edit ...func(*Deps)) (*fixture, *signCheck) {
	t.Helper()
	actions := swap(t, actionsJSON, `"bind_sha":"none"`, `"bind_sha":"repo_head"`)
	actions = swap(t, actions, `"revert":{"kind":"action"`,
		`"validation":[{"id":"`+checkRule1+`","stages":["sign"]},{"id":"`+checkRule2+`","stages":["propose","sign"]},{"id":"at_run","stages":["execute"]}],"revert":{"kind":"action"`)
	files, err := load(t, actions, `{"create_issue":{"min_approvals":2,"sign_check":true}}`, usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	check := &signCheck{got: SignCheck{Version: "0123456789abcdef", CurrentSHA: headSHA, Checked: []string{checkRule1, checkRule2}}}
	f := newFixtureWith(t, files, append(edit, func(d *Deps) { d.Sign = check })...)
	f.put("prop-0001", func(p *approval.Proposal) { p.BoundSHA = headSHA })
	return f, check
}

func TestSignCheck_SignsWhileCommitIsSame(t *testing.T) {
	f, check := boundFixture(t)
	value := f.cardOf("prop-0001")
	code, body := f.approve(alice, value)
	want(t, code, body, 200, outcome("recorded", "", 1, 2))
	code, body = f.approve(bob, value)
	want(t, code, body, 200, outcome("signed", "", 2, 2))
	if check.calls != 2 || f.delivery.count() != 1 {
		t.Fatalf("확인 %d번, 문서 %d개", check.calls, f.delivery.count())
	}
	var env struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(f.delivery.docs[0], &env); err != nil {
		t.Fatal(err)
	}
	payload, err := base64.RawURLEncoding.DecodeString(env.Payload)
	if err != nil || !strings.Contains(string(payload), headSHA) {
		t.Fatalf("승인 문서에 묶은 커밋이 없음: %s %v", payload, err)
	}
}

// 마지막 승인 직전에 달라진 것은 서명하지 않는다. 승인 수는 그대로이고, 되돌아오면 다시 누를 수 있다.
func TestSignCheck_RefusesBeforeSigning(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*signCheck)
		status int
		body   string
	}{
		"커밋이 바뀜":     {func(s *signCheck) { s.got.CurrentSHA = movedSHA }, 200, outcome("refused", "sha_mismatch", 1, 2)},
		"지금 커밋을 모름":  {func(s *signCheck) { s.got.CurrentSHA = "" }, 503, errBody("sign_check_unavailable")},
		"규칙에 어긋남":    {func(s *signCheck) { s.got.Refused = checkRule2 }, 200, outcome("refused", "sign_rule_refused", 1, 2)},
		"응답 없음":      {func(s *signCheck) { s.err = context.DeadlineExceeded }, 503, errBody("sign_check_unavailable")},
		"빠뜨린 규칙":     {func(s *signCheck) { s.got.Checked = []string{checkRule1} }, 503, errBody("sign_check_unavailable")},
		"정의에 없는 거부":  {func(s *signCheck) { s.got.Refused = "at_run" }, 503, errBody("sign_check_unavailable")},
		"다른 버전으로 판정": {func(s *signCheck) { s.got.Version = "fedcba9876543210" }, 503, errBody("sign_check_unavailable")},
	} {
		t.Run(name, func(t *testing.T) {
			f, check := boundFixture(t)
			value := f.cardOf("prop-0001")
			f.approve(alice, value)
			good := check.got
			tc.change(check)
			code, body := f.approve(bob, value)
			want(t, code, body, tc.status, tc.body)
			if s := f.state("prop-0001"); f.delivery.count() != 0 || s.Claimed || len(s.Approvers) != 1 {
				t.Fatalf("문서 %d개, 상태 %+v", f.delivery.count(), s)
			}
			check.got, check.err = good, nil
			code, body = f.approve(bob, value)
			want(t, code, body, 200, outcome("signed", "", 2, 2))
		})
	}
}

// 근거를 보이는 클릭은 확인을 기다리지 않는다. 본 뒤에 누른 승인은 확인을 거친다.
func TestSignCheck_EvidenceDoesNotWait(t *testing.T) {
	s := &evidenceSource{severity: map[string]string{"person:alice": "alice-sees", "person:bob": "bob-sees"}}
	f, check := boundFixture(t, func(d *Deps) { d.Evidence = s })
	value, good := f.cardOf("prop-0001"), check.got
	check.hook = func(ctx context.Context) { <-ctx.Done() }
	code, body := f.approve(alice, value)
	seen := confirm(t, code, body, "", 0, "alice-sees")
	if check.calls != 0 {
		t.Fatalf("근거를 보이면서 확인 %d번", check.calls)
	}
	check.hook = nil
	for _, tc := range []struct {
		change func()
		status int
		body   string
	}{
		{func() { check.err = context.DeadlineExceeded }, 503, errBody("sign_check_unavailable")},
		{func() { check.got.CurrentSHA = movedSHA }, 200, outcome("refused", "sha_mismatch", 0, 2)},
		{func() { check.got.Refused = checkRule2 }, 200, outcome("refused", "sign_rule_refused", 0, 2)},
	} {
		check.got, check.err = good, nil
		tc.change()
		code, body = f.approve(alice, seen)
		want(t, code, body, tc.status, tc.body)
		f.wantApprovers("")
	}
	check.got, check.err = good, nil
	code, body = f.approve(alice, seen)
	want(t, code, body, 200, outcome("recorded", "", 1, 2))
	code, body = f.approve(bob, value)
	seen = confirm(t, code, body, "", 1, "bob-sees")
	check.got.CurrentSHA = movedSHA
	code, body = f.approve(bob, seen)
	want(t, code, body, 200, outcome("refused", "sha_mismatch", 1, 2))
	check.got = good
	code, body = f.approve(bob, seen)
	want(t, code, body, 200, outcome("signed", "", 2, 2))
	if check.calls != 6 {
		t.Fatalf("확인 %d번", check.calls)
	}
}

// slowSource는 원본을 읽을 때마다 wait만큼 걸린다.
type slowSource struct {
	approval.ProposalSource
	wait *time.Duration
}

func (s slowSource) Proposal(ctx context.Context, id string) (approval.Proposal, error) {
	select {
	case <-time.After(*s.wait):
	case <-ctx.Done():
		return approval.Proposal{}, ctx.Err()
	}
	return s.ProposalSource.Proposal(ctx, id)
}

// 확인에 시간을 쓴 클릭은 선점하지 않고 다시 누르게 한다. 선점했으면 뒤의 읽기가 시간 제한까지 걸려도 서명을 마친다.
func TestSignCheck_ClaimsOnlyWithTimeToSign(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait time.Duration
		f, check := boundFixture(t, func(d *Deps) { d.Source = slowSource{d.Source, &wait} })
		value := f.cardOf("prop-0001")
		code, body := f.approve(alice, value)
		want(t, code, body, 200, outcome("recorded", "", 1, 2))

		const callTimeout = 2 * time.Second // proposalapi의 요청 시간 제한
		for _, took := range []time.Duration{clickTimeout - callTimeout + time.Millisecond, clickTimeout - signReserve + time.Millisecond} {
			check.hook = func(context.Context) {
				time.Sleep(took)
				wait, f.detailWait = callTimeout, callTimeout
			}
			code, body = f.approve(bob, value)
			want(t, code, body, 503, errBody("sign_check_unavailable"))
			if s := f.state("prop-0001"); s.Claimed || s.Finished || len(s.Approvers) != 1 || f.delivery.count() != 0 {
				t.Fatalf("확인 %s: 상태 %+v, 문서 %d개", took, s, f.delivery.count())
			}
			wait, f.detailWait = 0, 0
		}

		check.hook = func(context.Context) {
			time.Sleep(clickTimeout - signReserve - time.Millisecond)
			wait, f.detailWait = callTimeout, callTimeout
		}
		code, body = f.approve(bob, value)
		want(t, code, body, 200, outcome("signed", "", 2, 2))
		if s := f.state("prop-0001"); !s.Finished || f.delivery.count() != 1 {
			t.Fatalf("상태 %+v, 문서 %d개", s, f.delivery.count())
		}
	})
}

// 확인하는 동안 제안의 기한이 지나면 선점하지 않는다.
func TestSignCheck_ExpiresWhileChecking(t *testing.T) {
	f, check := boundFixture(t)
	value := f.cardOf("prop-0001")
	f.approve(alice, value)
	check.hook = func(context.Context) { f.now = t0.Add(2 * time.Hour) }
	code, body := f.approve(bob, value)
	want(t, code, body, 200, outcome("refused", "expired", 1, 2))
	if s := f.state("prop-0001"); s.Claimed || s.Finished || len(s.Approvers) != 1 {
		t.Fatalf("상태 %+v", s)
	}
}

// lastLog는 마지막 요청의 로그다.
func (f *fixture) lastLog() map[string]any {
	f.t.Helper()
	lines := strings.Split(strings.TrimSpace(f.log.String()), "\n")
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil {
		f.t.Fatal(err)
	}
	return got
}

// 요청 로그에는 어긋난 규칙의 ID만 더한다. 정의에 없는 글자는 온톨로지가 준 것이라 남기지 않는다.
func TestSignCheck_LogsRefusedRule(t *testing.T) {
	f, check := boundFixture(t)
	value := f.cardOf("prop-0001")
	check.got.Refused = checkRule2
	f.approve(alice, value)
	if got := f.lastLog(); got["sign_rule"] != checkRule2 || got["code"] != "sign_rule_refused" || got["err"] != nil {
		t.Fatalf("로그 %v", got)
	}
	check.got.Refused = "secret-answer"
	f.approve(alice, value)
	if got := f.lastLog(); got["sign_rule"] != nil || got["code"] != "sign_check_unavailable" {
		t.Fatalf("로그 %v", got)
	}
	check.got.Refused = ""
	f.approve(alice, value)
	if got := f.lastLog(); got["sign_rule"] != nil || got["outcome"] != "recorded" {
		t.Fatalf("로그 %v", got)
	}
	if strings.Contains(f.log.String(), "secret-") {
		t.Fatalf("로그에 제안이나 답의 내용이 있음: %s", f.log)
	}
}

// 이미 승인한 사람에게는 온톨로지에 묻지 않고 중복이라고 답한다.
func TestSignCheck_DuplicateClickComesFirst(t *testing.T) {
	f, check := boundFixture(t)
	value := f.cardOf("prop-0001")
	f.approve(alice, value)
	for _, broke := range []func(){
		func() { check.got.CurrentSHA = movedSHA },
		func() { check.err = context.DeadlineExceeded },
	} {
		broke()
		code, body := f.approve(alice, value)
		want(t, code, body, 200, outcome("refused", "duplicate_click", 1, 2))
	}
	if s := f.state("prop-0001"); check.calls != 1 || s.Claimed || len(s.Approvers) != 1 {
		t.Fatalf("확인 %d번, 상태 %+v", check.calls, s)
	}
}

// 거절은 실행을 막기만 하므로 확인을 기다리지 않는다.
func TestSignCheck_RejectDoesNotWait(t *testing.T) {
	f, check := boundFixture(t)
	value := f.cardOf("prop-0001")
	check.err = errors.New("온톨로지 멈춤")
	code, body := f.press(alice, "approval.reject", value)
	want(t, code, body, 200, outcome("rejected", "", 0, 0))
	if check.calls != 0 {
		t.Fatalf("확인 %d번", check.calls)
	}
}

// 커밋을 묶지 않는 정의에 커밋이 온 제안과, 묶는 정의에 커밋이 없는 제안은 받지 않는다.
func TestSignCheck_IntakeFollowsDefinition(t *testing.T) {
	f, _ := boundFixture(t)
	f.put("prop-0001", nil)
	code, body := f.propose("prop-0001")
	want(t, code, body, 422, errBody("invalid_proposal"))

	files, err := load(t, string(defs.ActionsJSON), `{"block_ip":{"min_approvals":2,"sign_check":true}}`, usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	f = newFixtureWith(t, files, func(d *Deps) { d.Sign = &signCheck{} })
	f.version, f.params = "ab81c8a3d1eec975", signature.Params{}
	f.put("prop-0001", func(p *approval.Proposal) { p.Action, p.Target, p.BoundSHA = "block_ip", "203.0.113.10/32", headSHA })
	code, body = f.propose("prop-0001")
	want(t, code, body, 422, errBody("bound_sha_unsupported"))
}

func TestSignCheck_Rules(t *testing.T) {
	for _, tc := range []struct{ name, rules, want string }{
		{"규칙을 확인함", `{"block_ip":{"min_approvals":2,"sign_check":true}}`, ""},
		{"커밋을 확인함", `{"open_pr":{"min_approvals":1,"sign_check":true}}`, ""},
		{"확인하면서 건너뜀", `{"block_ip":{"min_approvals":2,"sign_check":true,"skip_sign_rules":true}}`, "함께"},
		{"확인할 것이 없음", `{"unblock_ip":{"min_approvals":1,"sign_check":true}}`, "sign_check"},
		{"사람 승인이 없는 액션", `{"post_review_comment":{"min_approvals":0,"sign_check":true}}`, "사람 승인이 없는"},
	} {
		_, err := load(t, string(defs.ActionsJSON), tc.rules, usersJSON)
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, 원하는 글 %q", tc.name, err, tc.want)
		}
	}
}

func TestNew_SignCheckNeedsChecker(t *testing.T) {
	f, _ := boundFixture(t)
	deps := f.deps
	deps.Sign = nil
	if _, err := New(deps); err == nil || !strings.Contains(err.Error(), "SignChecker") {
		t.Fatalf("확인할 곳 없이 켜짐: %v", err)
	}
}
