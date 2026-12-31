package approval

import (
	"context"
	"errors"
	"time"
)

// ErrNoEnvelope는 저장한 승인 문서가 없다는 오류다.
var ErrNoEnvelope = errors.New("저장한 승인 문서가 없음")

// EnvelopeStore는 서명한 승인 문서를 읽어 갈 때까지 보관한다. Handler.KeepEnvelope인 행동의 문서만 들어온다.
type EnvelopeStore interface {
	// PrepareEnvelopes는 문서를 저장하고 읽고 지울 수 있는지 확인한다. 나머지 메서드보다 먼저 부른다.
	PrepareEnvelopes(ctx context.Context) error
	// FinishSigned는 StateStore.Finish의 성공 기록과 문서 저장을 한 트랜잭션으로 한다. 규약은 Finish와 같다.
	FinishSigned(ctx context.Context, id string, envelope []byte, at time.Time) error
	// Envelope는 저장한 문서를 돌려준다. 없으면 ErrNoEnvelope.
	Envelope(ctx context.Context, id string) ([]byte, error)
	// DeleteEnvelopes는 제안 기한이 before보다 앞선 문서를 지우고 지운 수를 돌려준다. 승인 상태는 남는다.
	DeleteEnvelopes(ctx context.Context, before time.Time) (int64, error)
}

// WithEnvelopes는 KeepEnvelope인 행동의 승인 문서를 둘 곳을 정한다. 게이트의 Store와 같은 DB여야 한다.
func (g *Gate) WithEnvelopes(s EnvelopeStore) *Gate {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.envelopes = s
	return g
}

func (g *Gate) getEnvelopes() EnvelopeStore {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.envelopes
}

// keep은 서명 결과와 승인 문서를 함께 저장한다.
func (g *Gate) keep(ctx context.Context, id string, envelope []byte) error {
	s := g.getEnvelopes()
	if s == nil {
		return errors.New("승인 문서를 둘 저장소가 없음")
	}
	return s.FinishSigned(ctx, id, envelope, g.now())
}
