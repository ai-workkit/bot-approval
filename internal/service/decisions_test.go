package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/approval/sqlitestore"
	"github.com/ai-workkit/bot-approval/defs"
)

// recorder는 온톨로지처럼 같은 결정을 하나로 기록하는 가짜 API다.
type recorder struct {
	mu       sync.Mutex
	answer   func(id string, d approval.Decision) error // nil이면 기록함
	calls    []string                                   // <제안> <종류> <사람>
	recorded map[string][]approval.Decision
}

func (r *recorder) Decide(_ context.Context, id string, d approval.Decision) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, strings.TrimSpace(id+" "+string(d.Kind)+" "+d.Actor))
	if r.answer != nil {
		if err := r.answer(id, d); err != nil {
			return err
		}
	}
	if r.recorded == nil {
		r.recorded = map[string][]approval.Decision{}
	}
	if !slices.Contains(r.recorded[id], d) {
		r.recorded[id] = append(r.recorded[id], d)
	}
	return nil
}

func (r *recorder) set(answer func(string, approval.Decision) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

func (r *recorder) kinds(id string) []approval.EventKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []approval.EventKind
	for _, d := range r.recorded[id] {
		out = append(out, d.Kind)
	}
	return out
}

var errDown = errors.New("온톨로지가 멈춤")

func down(string, approval.Decision) error { return errDown }

func (f *fixture) sender(api DecisionAPI) *DecisionSender {
	return NewDecisionSender(f.store, api, slog.New(slog.NewJSONHandler(f.log, nil)))
}

func (f *fixture) left() []string {
	f.t.Helper()
	ids, err := f.store.UnsentDecisions(context.Background(), "", 100)
	if err != nil {
		f.t.Fatal(err)
	}
	return ids
}

// 온톨로지가 멈춰도 승인과 서명은 그대로 끝나고, 돌아오면 일어난 순서로 모두 간다.
func TestDecisions_OutageKeepsApprovalAndOrder(t *testing.T) {
	api := &recorder{answer: down}
	f := newFixture(t)
	s := f.sender(api)
	value := f.cardOf("prop-0001")
	s.sendAll(t.Context())
	if got := api.take(); len(got) != 0 {
		t.Fatalf("결정이 없는데 보냄: %v", got)
	}

	code, body := f.approve(alice, value)
	want(t, code, body, http.StatusOK, `{"outcome":"recorded","code":"","approvals":1,"required":2}`)
	s.sendAll(t.Context())
	f.now = f.now.Add(time.Minute)
	code, body = f.approve(bob, value)
	want(t, code, body, http.StatusOK, `{"outcome":"signed","code":"","approvals":2,"required":2}`)
	if f.delivery.count() != 1 {
		t.Fatalf("승인 문서 %d개", f.delivery.count())
	}
	s.sendAll(t.Context())
	// 앞의 결정을 보내지 못하면 뒤의 결정은 보내지 않는다.
	if got := api.take(); !slices.Equal(got, []string{"prop-0001 approval person:alice", "prop-0001 approval person:alice"}) {
		t.Fatalf("보낸 것 %v", got)
	}
	if got := f.left(); len(got) != 1 {
		t.Fatalf("남은 제안 %v", got)
	}

	api.set(nil)
	s.sendAll(t.Context())
	wanted := []approval.Decision{
		{Kind: approval.EventApproval, Actor: "person:alice", Role: "member", At: t0},
		{Kind: approval.EventApproval, Actor: "person:bob", Role: "member", At: t0.Add(time.Minute)},
		{Kind: approval.EventSigned, At: t0.Add(time.Minute)},
	}
	if got := api.recorded["prop-0001"]; !reflect.DeepEqual(got, wanted) {
		t.Fatalf("기록 %+v", got)
	}
	api.take()
	s.sendAll(t.Context())
	if got := api.take(); len(got) != 0 || len(f.left()) != 0 {
		t.Fatalf("끝난 결정을 다시 보냄: %v, 남은 제안 %v", got, f.left())
	}
}

func TestDecisions_Reject(t *testing.T) {
	api := &recorder{}
	f := newFixture(t)
	value := f.cardOf("prop-0001")
	f.approve(alice, value)
	code, body := f.press(bob, "approval.reject", value)
	want(t, code, body, http.StatusOK, `{"outcome":"rejected","code":"","approvals":0,"required":0}`)
	f.sender(api).sendAll(t.Context())
	got := api.recorded["prop-0001"]
	if len(got) != 2 || got[1] != (approval.Decision{Kind: approval.EventRejected, Actor: "person:bob", Role: "member", At: t0}) {
		t.Fatalf("기록 %+v", got)
	}
}

// 서명과 전달의 실패도 보낸다. 오류 문구는 보내지 않는다.
func TestDecisions_Failures(t *testing.T) {
	for name, tc := range map[string]struct {
		breakIt func(*fixture)
		kinds   []approval.EventKind
		refusal string
	}{
		"서명 실패": {func(f *fixture) { f.detailErr, f.detailOK = errors.New("secret"), 1 },
			[]approval.EventKind{"approval", "approval", "failed"}, "sign_failed"},
		"전달 실패": {func(f *fixture) { f.delivery.err = errors.New("secret") },
			[]approval.EventKind{"approval", "approval", "signed", "failed"}, "delivery_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &recorder{}
			f := newFixture(t)
			value := f.cardOf("prop-0001")
			f.approve(alice, value)
			tc.breakIt(f)
			code, body := f.approve(bob, value)
			want(t, code, body, http.StatusOK, `{"outcome":"failed","code":"`+tc.refusal+`","approvals":2,"required":2}`)
			f.sender(api).sendAll(t.Context())
			got := api.recorded["prop-0001"]
			if !slices.Equal(api.kinds("prop-0001"), tc.kinds) || got[len(got)-1].Refusal != tc.refusal {
				t.Fatalf("기록 %+v", got)
			}
		})
	}
}

// 정책 승인은 사람과 역할 없이 정책의 이름으로 보낸다.
func TestDecisions_Policy(t *testing.T) {
	for name, tc := range map[string]struct {
		actions string
		breakIt func(*fixture)
		kinds   []approval.EventKind
	}{
		"서명": {string(defs.ActionsJSON), func(*fixture) {}, []approval.EventKind{"approval", "signed"}},
		"저장 실패": {string(defs.ActionsJSON), func(f *fixture) { f.store.finishSigned = errors.New("disk full") },
			[]approval.EventKind{"approval", "failed"}},
		"전달 실패": {guardPolicyActions(t), func(f *fixture) { f.delivery.err = errors.New("disk full") },
			[]approval.EventKind{"approval", "signed", "failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			api := &recorder{}
			f, _ := policyFixtureFor(t, tc.actions)
			tc.breakIt(f)
			f.propose("prop-0001")
			f.sender(api).sendAll(t.Context())
			got := api.recorded["prop-0001"]
			if !slices.Equal(api.kinds("prop-0001"), tc.kinds) ||
				got[0] != (approval.Decision{Kind: approval.EventApproval, Actor: "policy:post_review_comment@" + policyVersion, At: t0}) {
				t.Fatalf("기록 %+v", got)
			}
		})
	}
}

// 거부한 클릭은 제안의 상태를 바꾸지 않아 보내지 않는다.
func TestDecisions_RefusedClickIsNotSent(t *testing.T) {
	f := newFixture(t)
	value := f.cardOf("prop-0001")
	f.approve(carol, value) // 요청한 사람
	f.approve(dave, value)  // 다른 팀
	if got := f.left(); len(got) != 0 {
		t.Fatalf("보낼 제안 %v", got)
	}
}

// 온톨로지가 받지 않겠다고 답한 결정은 건너뛰고 뒤의 결정을 보낸다.
func TestDecisions_RefusedDecisionDoesNotBlock(t *testing.T) {
	api := &recorder{answer: func(_ string, d approval.Decision) error {
		if d.Actor == "person:alice" {
			return &DecisionRefusedError{Code: "bad_request"}
		}
		return nil
	}}
	f := newFixture(t)
	value := f.cardOf("prop-0001")
	f.approve(alice, value)
	f.approve(bob, value)
	s := f.sender(api)
	s.sendAll(t.Context())
	s.sendAll(t.Context())
	if got := api.take(); !slices.Equal(got, []string{"prop-0001 approval person:alice", "prop-0001 approval person:bob", "prop-0001 signed"}) {
		t.Fatalf("보낸 것 %v", got)
	}
	if log := f.log.String(); !strings.Contains(log, `"kind":"approval","code":"bad_request"`) {
		t.Fatalf("로그 %s", log)
	}
}

// 보냈다고 적기 전에 죽으면 다시 시작해서 같은 결정을 보낸다. 온톨로지에는 하나만 남는다.
func TestDecisions_ResumeAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	states, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(d *Deps) { d.States = states })
	f.store.StateStore = states
	value := f.cardOf("prop-0001")
	f.approve(alice, value)
	f.approve(bob, value)
	api := &recorder{}
	f.store.finishDecision = errors.New("DB가 끊김")
	f.sender(api).sendAll(t.Context())
	if err := states.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := sqlitestore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	NewDecisionSender(reopened, api, slog.New(slog.DiscardHandler)).sendAll(t.Context())
	wanted := []string{"prop-0001 approval person:alice", "prop-0001 approval person:alice", "prop-0001 approval person:bob", "prop-0001 signed"}
	if got := api.take(); !slices.Equal(got, wanted) {
		t.Fatalf("보낸 것 %v", got)
	}
	if got := api.kinds("prop-0001"); !slices.Equal(got, []approval.EventKind{"approval", "approval", "signed"}) {
		t.Fatalf("기록 %v", got)
	}
}

// 한 제안만 실패하면 나머지는 보내고, 잇따라 실패하면 멈춘 것으로 보고 쉰다.
func TestDecisions_FailureScope(t *testing.T) {
	f := newFixture(t)
	var all []string
	for i := range 6 {
		id := fmt.Sprintf("prop-000%d", i+1)
		f.put(id, nil)
		f.approve(alice, f.cardOf(id))
		all = append(all, id)
	}
	api := &recorder{answer: func(id string, _ approval.Decision) error {
		if id == "prop-0002" {
			return errDown
		}
		return nil
	}}
	s := f.sender(api)
	s.sendAll(t.Context())
	if got := f.left(); len(api.take()) != 6 || !slices.Equal(got, []string{"prop-0002"}) {
		t.Fatalf("남은 제안 %v", got)
	}

	for _, id := range all {
		f.approve(bob, f.repeatCard(id))
	}
	api.set(down)
	s.sendAll(t.Context())
	if got := api.take(); len(got) != maxDecisionFailures {
		t.Fatalf("멈춘 온톨로지에 %d번 보냄", len(got))
	}
}

// 깨우지 않아도 주기마다 다시 보내고, 깨우면 기다리지 않는다.
func TestDecisionSender_RetriesOnTickAndWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &recorder{answer: down}
		states := &listStore{ids: []string{"p1"}}
		s := NewDecisionSender(states, api, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		synctest.Wait()
		if got := api.take(); len(got) != 1 {
			t.Fatalf("시작할 때 %v", got)
		}
		time.Sleep(decisionInterval)
		synctest.Wait()
		if got := api.take(); len(got) != 1 {
			t.Fatalf("한 주기 뒤 %v", got)
		}
		s.Wake()
		s.Wake()
		synctest.Wait()
		if got := api.take(); len(got) == 0 {
			t.Fatal("깨웠는데 보내지 않음")
		}
		cancel()
		<-done
	})
}

// listStore는 승인 하나짜리 제안들을 늘 남은 것으로 돌려준다.
type listStore struct {
	approval.StateStore
	ids []string
}

func (l *listStore) UnsentDecisions(_ context.Context, after string, _ int) ([]string, error) {
	if after != "" {
		return nil, nil
	}
	return l.ids, nil
}

func (l *listStore) Get(_ context.Context, id string) (approval.State, error) {
	return approval.State{ID: id, Approvers: []string{"person:a"}, Roles: []string{"member"}, ApprovedAt: []time.Time{t0}}, nil
}

// 클릭과 정책 승인이 끝나면 보내는 쪽을 깨운다.
func TestInteractions_WakeSender(t *testing.T) {
	woken := 0
	f := newFixture(t, func(d *Deps) { d.Decided = func() { woken++ } })
	value := f.cardOf("prop-0001")
	if woken != 0 {
		t.Fatal("결정이 없는 접수에서 깨움")
	}
	f.approve(alice, value)
	if woken != 1 {
		t.Fatalf("%d번 깨움", woken)
	}
}
