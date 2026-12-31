package approval

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeEnvelopes는 게이트의 저장소에 결과를 적고 문서를 메모리에 둔다.
type fakeEnvelopes struct {
	EnvelopeStore
	store Store
	docs  map[string]string
	err   error
}

func (f *fakeEnvelopes) FinishSigned(ctx context.Context, id string, envelope []byte, at time.Time) error {
	if f.err != nil {
		return f.err
	}
	if err := f.store.Finish(ctx, id, nil, at); err != nil {
		return err
	}
	f.docs[id] = string(envelope)
	return nil
}

func keepGate(t *testing.T, issuer Issuer, keep bool) (*Gate, *fakeRecorder, *fakeEnvelopes) {
	t.Helper()
	g, rec := cardGate(t, issuer)
	kept := &fakeEnvelopes{store: g.store, docs: map[string]string{}}
	g.WithEnvelopes(kept)
	g.Register("block_ip", Handler{Approvers: func(string) bool { return true }, KeepEnvelope: keep})
	if err := g.Propose(ctx, cardProposal(cardA)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApproveCard(ctx, "p1", "lead-a", "", cardA); err != nil {
		t.Fatal(err)
	}
	return g, rec, kept
}

// 저장소에 두는 문서는 부른 쪽에 돌려주지 않는다. 돌려주면 bot-guard 폴더로 넘어갈 수 있다.
func TestKeepEnvelope_StoresInsteadOfReturning(t *testing.T) {
	g, rec, kept := keepGate(t, stubIssuer{}, true)
	res, err := g.ApproveCard(ctx, "p1", "lead-b", "", cardA)
	if err != nil || !res.Kept || res.Envelope != "" || kept.docs["p1"] != "doc" {
		t.Fatalf("%+v %v, 문서 %v", res, err, kept.docs)
	}
	wantKinds(t, rec, EventProposed, EventApproval, EventApproval, EventSigned)
	if _, err := g.ApproveCard(ctx, "p1", "lead-c", "", cardA); !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("다시 누름: %v", err)
	}
}

func TestKeepEnvelope_OffReturnsEnvelope(t *testing.T) {
	g, _, kept := keepGate(t, stubIssuer{}, false)
	res, err := g.ApproveCard(ctx, "p1", "lead-b", "", cardA)
	if err != nil || res.Kept || res.Envelope != "doc" || len(kept.docs) != 0 {
		t.Fatalf("%+v %v, 문서 %v", res, err, kept.docs)
	}
}

// 문서를 저장하지 못하면 넘길 길이 없다. 서명 실패로 끝내고 문서를 돌려주지 않는다.
func TestKeepEnvelope_StoreFailureIsSignFailure(t *testing.T) {
	for name, setup := range map[string]func(*Gate, *fakeEnvelopes){
		"쓰기 실패":   func(_ *Gate, kept *fakeEnvelopes) { kept.err = errors.New("disk full") },
		"둘 곳이 없음": func(g *Gate, _ *fakeEnvelopes) { g.WithEnvelopes(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			g, rec, kept := keepGate(t, stubIssuer{}, true)
			setup(g, kept)
			res, err := g.ApproveCard(ctx, "p1", "lead-b", "", cardA)
			if !errors.Is(err, ErrSignFailed) || res.Kept || res.Envelope != "" {
				t.Fatalf("%+v %v", res, err)
			}
			wantKinds(t, rec, EventProposed, EventApproval, EventApproval, EventFailed)
			if r, err := g.store.Get(ctx, "p1"); err != nil || !r.Finished || r.RunErr == "" {
				t.Fatalf("상태 %+v %v", r, err)
			}
		})
	}
}
