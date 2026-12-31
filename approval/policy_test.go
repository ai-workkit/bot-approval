package approval

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	policyApprover = "policy:post_review_comment@0123456789abcdef"
	policySHA      = "0123456789abcdef0123456789abcdef01234567"
)

type policyIssuer struct {
	mu   sync.Mutex
	recs []Record
}

func (*policyIssuer) Issue(Record, time.Time) ([]byte, error) {
	return nil, errors.New("사람 승인 경로")
}

func (i *policyIssuer) IssuePolicy(rec Record, _ time.Time) ([]byte, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.recs = append(i.recs, rec)
	return []byte("doc"), nil
}

// policyGate는 action을 Policy로 등록하고 제안 하나를 낸다.
func policyGate(t *testing.T, action string, h Handler, edit func(*Proposal)) (*Gate, *clock, *fakeRecorder, *policyIssuer) {
	t.Helper()
	c, rec, issuer := &clock{t: t0}, &fakeRecorder{}, &policyIssuer{}
	g := New(nil, c.now).WithRecorder(rec).WithIssuer(issuer)
	g.Register(action, h)
	p := Proposal{
		ID: "p1", Action: action, Target: "pr:1", Reason: "review", RequestedBy: "bot:review-bot",
		BoundSHA: policySHA, ExpiresAt: t0.Add(time.Hour), Required: 1, TraceParent: testTrace,
		CardSHA256: strings.Repeat("a", 64),
	}
	if edit != nil {
		edit(&p)
	}
	if err := g.Propose(ctx, p); err != nil {
		t.Fatal(err)
	}
	return g, c, rec, issuer
}

func (g *Gate) policyClick(sha string) (Result, error) {
	return g.ApprovePolicy(ctx, "p1", policyApprover, sha, strings.Repeat("a", 64))
}

func TestApprovePolicy_SignsOnce(t *testing.T) {
	g, _, rec, issuer := policyGate(t, PolicyAction, Handler{Policy: true}, nil)
	res, err := g.policyClick(policySHA)
	if err != nil || res.Envelope != "doc" || res.Approvals != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	wantKinds(t, rec, EventProposed, EventApproval, EventSigned)
	if len(issuer.recs) != 1 || len(issuer.recs[0].Approvers) != 0 {
		t.Fatalf("서명자가 받은 상태 %+v", issuer.recs)
	}
	got, err := g.store.Get(ctx, "p1")
	if err != nil || !slices.Equal(got.Approvers, []string{policyApprover}) || !got.Finished {
		t.Fatalf("저장한 상태 %+v %v", got, err)
	}
	if res, err := g.policyClick(policySHA); !errors.Is(err, ErrAlreadyExecuted) || res.Envelope != "" || len(issuer.recs) != 1 {
		t.Fatalf("두 번째 발급: %+v %v", res, err)
	}
}

func TestApprovePolicy_ConcurrentCallsSignOnce(t *testing.T) {
	g := New(nil, func() time.Time { return t0 })
	issuer := &policyIssuer{}
	g.WithIssuer(issuer).Register(PolicyAction, Handler{Policy: true})
	if err := g.Propose(ctx, Proposal{
		ID: "p1", Action: PolicyAction, Target: "pr:1", RequestedBy: "bot:review-bot", BoundSHA: policySHA,
		ExpiresAt: t0.Add(time.Hour), CardSHA256: strings.Repeat("a", 64),
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { _, _ = g.policyClick(policySHA) })
	}
	wg.Wait()
	if len(issuer.recs) != 1 {
		t.Fatalf("서명 %d회", len(issuer.recs))
	}
}

// 필요한 승인이 0으로 적힌 다른 액션이 이 길로 새지 않는다. Policy를 잘못 켜도 마찬가지다.
func TestApprovePolicy_RefusesOtherActions(t *testing.T) {
	for _, action := range []string{"create_issue", "close_issue", "block_ip", "open_pr", "promote_deploy", "dismiss_review_comment", "post_review_comment2"} {
		t.Run(action, func(t *testing.T) {
			g, _, _, issuer := policyGate(t, action, Handler{Policy: true}, func(p *Proposal) { p.Required = 0 })
			for _, who := range []string{policyApprover, PolicyPrefix + action + "@0123456789abcdef"} {
				res, err := g.ApprovePolicy(ctx, "p1", who, policySHA, strings.Repeat("a", 64))
				if !errors.Is(err, ErrNotAllowed) || res.Envelope != "" {
					t.Fatalf("%s: %+v %v", who, res, err)
				}
			}
			wantUnapproved(t, g, issuer)
		})
	}
}

func wantUnapproved(t *testing.T, g *Gate, issuer *policyIssuer) {
	t.Helper()
	got, err := g.store.Get(ctx, "p1")
	if err != nil || len(got.Approvers) != 0 || got.Claimed || len(issuer.recs) != 0 {
		t.Fatalf("승인이 남거나 서명함: %+v %v, 서명 %d회", got, err, len(issuer.recs))
	}
}

func TestApprovePolicy_Refusals(t *testing.T) {
	card := strings.Repeat("a", 64)
	type call struct{ approver, sha, card string }
	good := call{policyApprover, policySHA, card}
	for name, tc := range map[string]struct {
		handler Handler
		edit    func(*Proposal)
		after   time.Duration
		call    call
		want    error
	}{
		"기한 지남":         {Handler{Policy: true}, nil, time.Hour, good, ErrExpired},
		"커밋이 바뀜":        {Handler{Policy: true}, nil, 0, call{policyApprover, strings.Repeat("f", 40), card}, ErrSHAMismatch},
		"지금 커밋을 모름":     {Handler{Policy: true}, nil, 0, call{policyApprover, "", card}, ErrSHAMismatch},
		"커밋에 묶이지 않은 제안": {Handler{Policy: true}, func(p *Proposal) { p.BoundSHA = "" }, 0, call{policyApprover, "", card}, ErrSHAMismatch},
		"다른 카드":         {Handler{Policy: true}, nil, 0, call{policyApprover, policySHA, strings.Repeat("b", 64)}, ErrCardMismatch},
		"정책 승인을 켜지 않음":  {Handler{Approvers: func(string) bool { return true }}, nil, 0, good, ErrNotAllowed},
		"사람 승인 둘이 필요함":  {Handler{Policy: true, MinApprovals: 2}, nil, 0, good, ErrNotAllowed},
		"사람 ID로 부름":     {Handler{Policy: true}, nil, 0, call{"person:alice", policySHA, card}, ErrNotAllowed},
		"다른 액션의 정책":     {Handler{Policy: true}, nil, 0, call{"policy:create_issue@0123456789abcdef", policySHA, card}, ErrNotAllowed},
		"요청자와 승인자가 같음":  {Handler{Policy: true}, func(p *Proposal) { p.RequestedBy = policyApprover }, 0, good, ErrSelfApproval},
	} {
		t.Run(name, func(t *testing.T) {
			g, c, rec, issuer := policyGate(t, PolicyAction, tc.handler, tc.edit)
			c.t = t0.Add(tc.after)
			res, err := g.ApprovePolicy(ctx, "p1", tc.call.approver, tc.call.sha, tc.call.card)
			if !errors.Is(err, tc.want) || res.Envelope != "" {
				t.Fatalf("%+v %v, 원하는 오류 %v", res, err, tc.want)
			}
			wantKinds(t, rec, EventProposed, EventRefused)
			wantUnapproved(t, g, issuer)
		})
	}
}

// 사람은 정책 승인 액션을 승인하지도 거절하지도 못한다. 명단이 있어도 보지 않는다.
func TestApprovePolicy_HumanCannotDecide(t *testing.T) {
	g, _, _, issuer := policyGate(t, PolicyAction, Handler{Policy: true, Approvers: func(string) bool { return true }}, nil)
	if res, err := g.ApproveCard(ctx, "p1", "person:alice", policySHA, strings.Repeat("a", 64)); !errors.Is(err, ErrNotAllowed) || res.Envelope != "" {
		t.Fatalf("승인: %+v %v", res, err)
	}
	if err := g.Reject(ctx, "p1", "person:alice"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("거절: %v", err)
	}
	wantUnapproved(t, g, issuer)
}

// mixedStore는 선점 뒤 읽은 상태에 다른 승인자를 섞는다.
type mixedStore struct{ Store }

func (m mixedStore) Get(ctx context.Context, id string) (Record, error) {
	rec, err := m.Store.Get(ctx, id)
	if len(rec.Approvers) > 0 {
		rec.Approvers = append(rec.Approvers, "person:alice")
	}
	return rec, err
}

func TestApprovePolicy_OtherApproverStopsSigning(t *testing.T) {
	g, _, _, issuer := policyGate(t, PolicyAction, Handler{Policy: true}, nil)
	g.store = mixedStore{g.store}
	if res, err := g.policyClick(policySHA); !errors.Is(err, ErrSignFailed) || res.Envelope != "" || len(issuer.recs) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestApprovePolicy_NeedsPolicyIssuer(t *testing.T) {
	g, _, _, issuer := policyGate(t, PolicyAction, Handler{Policy: true}, nil)
	g.WithIssuer(stubIssuer{})
	if res, err := g.policyClick(policySHA); err == nil || res.Envelope != "" {
		t.Fatalf("%+v %v", res, err)
	}
	wantUnapproved(t, g, issuer)
}
