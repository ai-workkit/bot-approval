package storetest

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
)

// RunDecisions는 StateStore 구현이 결정을 순서대로 남기고 어디까지 보냈는지 세는지 검사한다. open은 테스트마다 빈 저장소를 돌려준다.
func RunDecisions(t *testing.T, open func(t *testing.T) approval.StateStore) {
	ctx := context.Background()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	create := func(t *testing.T, s approval.StateStore, id string, required int) {
		t.Helper()
		must(t, s.Create(ctx, approval.State{ID: id, Required: required, ExpiresAt: at.Add(time.Hour)}))
	}
	add := func(t *testing.T, s approval.StateStore, id, who, role string, when time.Time) {
		t.Helper()
		_, _, err := s.AddApproval(ctx, id, who, role, when)
		must(t, err)
	}
	unsent := func(t *testing.T, s approval.StateStore, after string, limit int, want ...string) {
		t.Helper()
		got, err := s.UnsentDecisions(ctx, after, limit)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("보낼 제안 %v %v, 원하는 값 %v", got, err, want)
		}
	}
	decisions := func(t *testing.T, s approval.StateStore, id string, want ...approval.Decision) {
		t.Helper()
		st, err := s.Get(ctx, id)
		if err != nil || !reflect.DeepEqual(st.Decisions(), want) {
			t.Fatalf("결정 %+v %v, 원하는 값 %+v", st.Decisions(), err, want)
		}
	}
	at2, at3, at4 := at.Add(time.Second), at.Add(2*time.Second), at.Add(3*time.Second)
	first := approval.Decision{Kind: approval.EventApproval, Actor: "person:a", Role: "member", At: at}
	second := approval.Decision{Kind: approval.EventApproval, Actor: "person:b", Role: "admin", At: at2}
	run := func(name string, f func(t *testing.T, s approval.StateStore)) {
		t.Run(name, func(t *testing.T) { f(t, open(t)) })
	}

	run("signed", func(t *testing.T, s approval.StateStore) {
		create(t, s, "p1", 2)
		unsent(t, s, "", 10)
		add(t, s, "p1", "person:a", "member", at)
		decisions(t, s, "p1", first)
		unsent(t, s, "", 10, "p1")
		add(t, s, "p1", "person:b", "admin", at2)
		// 선점만 남았으면 서명했는지 알 수 없다.
		decisions(t, s, "p1", first, second)
		must(t, s.Finish(ctx, "p1", nil, at3))
		decisions(t, s, "p1", first, second, approval.Decision{Kind: approval.EventSigned, At: at3})
	})

	run("rejected_keeps_first_role", func(t *testing.T, s approval.StateStore) {
		create(t, s, "p1", 2)
		add(t, s, "p1", "person:a", "member", at)
		must(t, s.Reject(ctx, "p1", "person:b", "admin", "wrong_target", at2))
		must(t, s.Reject(ctx, "p1", "person:c", "member", "other", at3))
		decisions(t, s, "p1", first, approval.Decision{Kind: approval.EventRejected, Actor: "person:b", Role: "admin", Refusal: "wrong_target", At: at2})
	})

	run("rejected_without_reason", func(t *testing.T, s approval.StateStore) {
		create(t, s, "p1", 2)
		must(t, s.Reject(ctx, "p1", "person:b", "admin", "", at2))
		must(t, s.Reject(ctx, "p1", "person:b", "admin", "other", at3))
		decisions(t, s, "p1", approval.Decision{Kind: approval.EventRejected, Actor: "person:b", Role: "admin", At: at2})
	})

	run("sign_failed", func(t *testing.T, s approval.StateStore) {
		create(t, s, "p1", 1)
		add(t, s, "p1", "person:a", "member", at)
		must(t, s.Finish(ctx, "p1", errors.New("secret detail"), at2))
		decisions(t, s, "p1", first, approval.Decision{Kind: approval.EventFailed, Refusal: "sign_failed", At: at2})
		if err := s.FailDelivery(ctx, "p1", at3); err == nil {
			t.Fatal("서명하지 못한 제안의 전달 실패를 받음")
		}
	})

	run("delivery_failed", func(t *testing.T, s approval.StateStore) {
		create(t, s, "p1", 1)
		add(t, s, "p1", "person:a", "member", at)
		if err := s.FailDelivery(ctx, "p1", at3); err == nil {
			t.Fatal("서명하기 전의 전달 실패를 받음")
		}
		must(t, s.Finish(ctx, "p1", nil, at3))
		must(t, s.FailDelivery(ctx, "p1", at4))
		if err := s.FailDelivery(ctx, "p1", at4); err == nil {
			t.Fatal("전달 실패를 두 번 받음")
		}
		if err := s.FailDelivery(ctx, "none", at4); !errors.Is(err, approval.ErrUnknownProposal) {
			t.Fatalf("없는 제안의 전달 실패: %v", err)
		}
		decisions(t, s, "p1", first, approval.Decision{Kind: approval.EventSigned, At: at3},
			approval.Decision{Kind: approval.EventFailed, Refusal: "delivery_failed", At: at4})
	})

	run("finish_decision_counts_in_order", func(t *testing.T, s approval.StateStore) {
		create(t, s, "p1", 2)
		add(t, s, "p1", "person:a", "member", at)
		add(t, s, "p1", "person:b", "admin", at2)
		must(t, s.Finish(ctx, "p1", nil, at3))
		done := func(seq, want int) {
			t.Helper()
			must(t, s.FinishDecision(ctx, "p1", seq, ""))
			if st, err := s.Get(ctx, "p1"); err != nil || st.DecisionsDone != want {
				t.Fatalf("%d번째 뒤: %d개 %v, 원하는 값 %d", seq, st.DecisionsDone, err, want)
			}
		}
		done(2, 0) // 앞의 결정이 남음
		done(1, 1)
		done(1, 1) // 다른 프로세스가 이미 적음
		done(2, 2)
		unsent(t, s, "", 10, "p1")
		must(t, s.FinishDecision(ctx, "p1", 3, "signed proposal_closed"))
		unsent(t, s, "", 10)
	})

	run("unsent_pages", func(t *testing.T, s approval.StateStore) {
		for _, id := range []string{"p1", "p2", "p3", "p4"} {
			create(t, s, id, 2)
			if id != "p3" {
				add(t, s, id, "person:a", "member", at)
			}
		}
		unsent(t, s, "", 2, "p1", "p2")
		unsent(t, s, "p2", 2, "p4")
		unsent(t, s, "p4", 2)
	})
}
