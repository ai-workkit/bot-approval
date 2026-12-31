package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
)

// EnvelopeStates는 승인 문서도 두는 상태 저장소다.
type EnvelopeStates interface {
	approval.StateStore
	approval.EnvelopeStore
}

// RunEnvelopes는 구현이 서명 결과와 승인 문서를 함께 남기고 기한이 지난 문서만 지우는지 검사한다.
// open은 테스트마다 PrepareEnvelopes를 마친 빈 저장소를 돌려준다.
func RunEnvelopes(t *testing.T, open func(t *testing.T) EnvelopeStates) {
	ctx := context.Background()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	claim := func(t *testing.T, s EnvelopeStates, id string, expires time.Time) {
		t.Helper()
		must(t, s.Create(ctx, approval.State{ID: id, Required: 1, ExpiresAt: expires}))
		if _, claimed, err := s.AddApproval(ctx, id, "person:a", "member", at); err != nil || !claimed {
			t.Fatalf("선점: %v %v", claimed, err)
		}
	}
	envelope := func(t *testing.T, s EnvelopeStates, id, want string) {
		t.Helper()
		got, err := s.Envelope(ctx, id)
		if want == "" {
			if !errors.Is(err, approval.ErrNoEnvelope) || got != nil {
				t.Fatalf("없어야 할 문서: %q %v", got, err)
			}
			return
		}
		if err != nil || string(got) != want {
			t.Fatalf("문서 %q %v, 원하는 값 %q", got, err, want)
		}
	}
	run := func(name string, f func(t *testing.T, s EnvelopeStates)) {
		t.Run(name, func(t *testing.T) { f(t, open(t)) })
	}

	run("signed_with_envelope", func(t *testing.T, s EnvelopeStates) {
		claim(t, s, "p1", at.Add(time.Hour))
		envelope(t, s, "p1", "")
		must(t, s.FinishSigned(ctx, "p1", []byte(`{"v":2}`), at))
		envelope(t, s, "p1", `{"v":2}`)
		if st, err := s.Get(ctx, "p1"); err != nil || !st.Finished || st.RunErr != "" || !st.FinishedAt.Equal(at) {
			t.Fatalf("상태 %+v %v", st, err)
		}
		envelope(t, s, "none", "")
	})

	run("unfinishable_keeps_nothing", func(t *testing.T, s EnvelopeStates) {
		if err := s.FinishSigned(ctx, "none", []byte("x"), at); !errors.Is(err, approval.ErrUnknownProposal) {
			t.Fatalf("없는 제안: %v", err)
		}
		must(t, s.Create(ctx, approval.State{ID: "open", Required: 1, ExpiresAt: at.Add(time.Hour)}))
		if err := s.FinishSigned(ctx, "open", []byte("x"), at); err == nil {
			t.Fatal("선점 전의 문서를 받음")
		}
		envelope(t, s, "open", "")
		claim(t, s, "failed", at.Add(time.Hour))
		must(t, s.Finish(ctx, "failed", errors.New("sign"), at))
		if err := s.FinishSigned(ctx, "failed", []byte("x"), at); err == nil {
			t.Fatal("실패로 끝난 제안의 문서를 받음")
		}
		envelope(t, s, "failed", "")
	})

	run("first_envelope_stays", func(t *testing.T, s EnvelopeStates) {
		claim(t, s, "p1", at.Add(time.Hour))
		must(t, s.FinishSigned(ctx, "p1", []byte("first"), at))
		if err := s.FinishSigned(ctx, "p1", []byte("second"), at); err == nil {
			t.Fatal("문서를 두 번 받음")
		}
		envelope(t, s, "p1", "first")
	})

	run("delete_expired", func(t *testing.T, s EnvelopeStates) {
		for id, expires := range map[string]time.Time{"old": at, "edge": at.Add(time.Minute), "live": at.Add(time.Hour)} {
			claim(t, s, id, expires)
			must(t, s.FinishSigned(ctx, id, []byte(id), at))
		}
		if n, err := s.DeleteEnvelopes(ctx, at.Add(time.Minute)); err != nil || n != 1 {
			t.Fatalf("지운 수 %d %v", n, err)
		}
		envelope(t, s, "old", "")
		envelope(t, s, "edge", "edge")
		envelope(t, s, "live", "live")
		// 문서를 지워도 다시 서명할 수 없다.
		if err := s.FinishSigned(ctx, "old", []byte("again"), at); err == nil {
			t.Fatal("지운 뒤 문서를 다시 받음")
		}
		if st, err := s.Get(ctx, "old"); err != nil || !st.Claimed || !st.Finished {
			t.Fatalf("상태 %+v %v", st, err)
		}
	})
}
