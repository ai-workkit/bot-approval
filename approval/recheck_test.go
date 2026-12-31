package approval

import (
	"context"
	"errors"
	"testing"
)

// recheckGate는 abc 커밋에 묶인 제안 p1을 승인 2명으로 접수한다. 지금 커밋과 오류는 시험이 바꾼다.
func recheckGate(t *testing.T) (g *Gate, rec *fakeRecorder, sha *string, fail *error, calls, runs *int) {
	t.Helper()
	sha, fail, calls, runs, rec = new("abc"), new(error), new(int), new(int), &fakeRecorder{}
	g = New(nil, (&clock{t: t0}).now).WithRecorder(rec)
	g.Register("open_pr", Handler{
		Approvers:    func(who string) bool { return who != "guest" },
		MinApprovals: 2,
		Recheck: func(_ context.Context, p Proposal) (string, error) {
			if p.ID != "p1" {
				return "", errors.New("다른 제안")
			}
			*calls++
			return *sha, *fail
		},
		Run: func(context.Context, string) error { *runs++; return nil },
	})
	if err := g.Propose(ctx, Proposal{
		ID: "p1", Action: "open_pr", Target: "repo", RequestedBy: "dev", BoundSHA: "abc",
		ExpiresAt: t0.Add(1e12), TraceParent: testTrace,
	}); err != nil {
		t.Fatal(err)
	}
	return g, rec, sha, fail, calls, runs
}

func TestRecheck_EveryApprovalReadsCommitAgain(t *testing.T) {
	g, rec, sha, _, calls, runs := recheckGate(t)
	// 부른 쪽이 넘긴 커밋은 보지 않는다. 클릭에는 커밋이 없다
	if res, err := g.Approve(ctx, "p1", "lead-a", ""); err != nil || res.Approvals != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, moved := range []string{"def", ""} {
		*sha = moved
		if _, err := g.Approve(ctx, "p1", "lead-b", "abc"); !errors.Is(err, ErrSHAMismatch) {
			t.Fatalf("지금 커밋 %q: %v", moved, err)
		}
		wantRefused(t, rec, "sha_mismatch")
	}
	if *runs != 0 {
		t.Fatal("커밋이 바뀐 제안을 실행함")
	}
	*sha = "abc"
	if res, err := g.Approve(ctx, "p1", "lead-b", ""); err != nil || !res.Executed || *calls != 4 {
		t.Fatalf("%+v %v 확인 %d번", res, err, *calls)
	}
}

func TestRecheck_FailureKeepsProposalOpen(t *testing.T) {
	g, rec, _, fail, _, runs := recheckGate(t)
	for _, tc := range []struct {
		err  error
		want error
		code string
	}{
		{errors.New("timeout"), ErrSignCheckUnavailable, "sign_check_unavailable"},
		{ErrSignRule, ErrSignRule, "sign_rule_refused"},
	} {
		*fail = tc.err
		if res, err := g.Approve(ctx, "p1", "lead-a", "abc"); !errors.Is(err, tc.want) || res.Approvals != 0 {
			t.Fatalf("%v: %+v %v", tc.err, res, err)
		}
		wantRefused(t, rec, tc.code)
		if _, err := g.CheckCard(ctx, "p1", "lead-a", "abc", ""); !errors.Is(err, tc.want) {
			t.Fatalf("보기만 한 클릭 %v: %v", tc.err, err)
		}
	}
	*fail = nil
	for _, who := range []string{"lead-a", "lead-b"} {
		if _, err := g.Approve(ctx, "p1", who, ""); err != nil {
			t.Fatal(err)
		}
	}
	if *runs != 1 {
		t.Fatalf("실행 %d번", *runs)
	}
}

// 다른 이유로 거부할 클릭은 확인을 부르지 않는다.
func TestRecheck_OnlyForAllowedClicks(t *testing.T) {
	g, _, _, _, calls, _ := recheckGate(t)
	for who, want := range map[string]error{"guest": ErrNotAllowed, "dev": ErrSelfApproval} {
		if _, err := g.Approve(ctx, "p1", who, ""); !errors.Is(err, want) {
			t.Errorf("%s: %v", who, err)
		}
	}
	if err := g.Reject(ctx, "p1", "lead-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Approve(ctx, "p1", "lead-a", ""); !errors.Is(err, ErrRejected) {
		t.Errorf("거절한 제안: %v", err)
	}
	if *calls != 0 {
		t.Fatalf("확인 %d번", *calls)
	}
}
