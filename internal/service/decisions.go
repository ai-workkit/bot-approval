package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
)

const (
	decisionPage     = 100
	decisionInterval = 30 * time.Second
	// maxDecisionFailures번 잇따라 실패하면 온톨로지가 멈춘 것으로 보고 다음 차례까지 쉰다.
	maxDecisionFailures = 3
)

// DecisionAPI는 결정을 온톨로지의 제안 기록에 남긴다. 같은 결정을 다시 보내도 하나로 기록돼야 한다.
type DecisionAPI interface {
	Decide(ctx context.Context, id string, d approval.Decision) error
}

// DecisionRefusedError는 온톨로지가 결정을 받지 않았고 다시 보내도 같다는 오류다.
type DecisionRefusedError struct{ Code string }

func (e *DecisionRefusedError) Error() string {
	return "온톨로지가 결정을 받지 않음: " + e.Code
}

// DecisionSender는 저장된 결정을 온톨로지에 보낸다. 승인과 서명은 기다리지 않고, 보내지 못한 결정은 DB에 남아 다시 보낸다.
type DecisionSender struct {
	states approval.StateStore
	api    DecisionAPI
	log    *slog.Logger
	wake   chan struct{}
}

// NewDecisionSender는 보내는 쪽을 만든다. Run을 불러야 보낸다.
func NewDecisionSender(states approval.StateStore, api DecisionAPI, log *slog.Logger) *DecisionSender {
	return &DecisionSender{states: states, api: api, log: log, wake: make(chan struct{}, 1)}
}

// Wake는 새 결정이 있을 수 있다고 알린다. 기다리지 않는다.
func (s *DecisionSender) Wake() {
	select {
	case s.wake <- struct{}{}:
	default: // 이미 깨울 일이 있음
	}
}

// Run은 ctx가 끝날 때까지 밀린 결정을 보낸다. 시작할 때, 깨울 때, 30초마다 한 차례씩 돈다.
func (s *DecisionSender) Run(ctx context.Context) {
	tick := time.NewTicker(decisionInterval)
	defer tick.Stop()
	for {
		s.sendAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

// sendAll은 밀린 결정을 한 차례 보낸다. 한 제안이 실패해도 다음 제안을 보낸다.
func (s *DecisionSender) sendAll(ctx context.Context) {
	failures := 0
	for after := ""; ; {
		ids, err := s.states.UnsentDecisions(ctx, after, decisionPage)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.log.Error("보낼 결정을 읽지 못함", "err", err.Error())
			return
		}
		if len(ids) == 0 {
			return
		}
		for _, id := range ids {
			err := s.send(ctx, id)
			if ctx.Err() != nil {
				return
			}
			if err == nil {
				failures = 0
				continue
			}
			s.log.Error("결정을 보내지 못함. 다시 보냄", "proposal_id", id, "err", err.Error())
			if failures++; failures == maxDecisionFailures {
				return
			}
		}
		after = ids[len(ids)-1]
	}
}

// send는 제안 하나의 남은 결정을 일어난 순서로 보낸다. 앞의 결정을 보내지 못하면 뒤의 결정도 보내지 않는다.
func (s *DecisionSender) send(ctx context.Context, id string) error {
	state, err := s.states.Get(ctx, id)
	if err != nil {
		return err
	}
	decisions := state.Decisions()
	for i := state.DecisionsDone; i < len(decisions); i++ {
		var refusal string
		d := decisions[i]
		err := s.api.Decide(ctx, id, d)
		if refused, ok := errors.AsType[*DecisionRefusedError](err); ok && refused.Code == codeBadRequest && d.Kind == approval.EventRejected && d.Refusal != "" {
			// 거절 이유를 모르는 판의 온톨로지일 수 있다. 이유 때문에 거절까지 잃지 않는다.
			s.log.Error("온톨로지가 이유를 적은 거절을 받지 않음. 이유를 빼고 보냄", "proposal_id", id, "code", refused.Code)
			d.Refusal = ""
			err = s.api.Decide(ctx, id, d)
		}
		if refused, ok := errors.AsType[*DecisionRefusedError](err); ok {
			// 붙들고 있으면 뒤의 결정까지 막힌다. 결정은 승인 상태에 그대로 남는다.
			refusal = string(d.Kind) + " " + refused.Code
			s.log.Error("온톨로지가 결정을 받지 않음. 다시 보내지 않음", "proposal_id", id, "kind", d.Kind, "code", refused.Code)
		} else if err != nil {
			return err
		}
		if err := s.states.FinishDecision(ctx, id, i+1, refusal); err != nil {
			return err
		}
	}
	return nil
}
