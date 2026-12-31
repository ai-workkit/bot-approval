package service

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/signature"
)

const (
	envelopeSweep = time.Minute
	// envelopeGrace는 기한이 지난 문서를 지우기 전의 여유다. 시계가 앞선 복제본이 다른 복제본이 아직 내주는 문서를 지우지 않게 한다.
	envelopeGrace = time.Minute
)

// envelope는 GET /v1/approvals/{id}/envelope다. 읽어도 상태가 바뀌지 않아 응답을 잃은 쪽이 다시 읽을 수 있다.
func (s *server) envelope(r *http.Request, _ []byte, e *entry) (int, any) {
	id := r.PathValue("id")
	if !proposalIDRE.MatchString(id) {
		return fail(e, http.StatusBadRequest, codeBadRequest, nil)
	}
	e.proposalID = id
	st, err := s.States.Get(r.Context(), id)
	switch {
	case errors.Is(err, approval.ErrUnknownProposal):
		return fail(e, http.StatusNotFound, codeUnknownProposal, nil)
	case err != nil:
		return fail(e, http.StatusServiceUnavailable, codeStoreUnavailable, err)
	}
	e.approvals, e.required = len(st.Approvers), st.Required
	switch {
	case !s.Now().Before(st.ExpiresAt):
		return fail(e, http.StatusGone, codeExpired, nil)
	case !st.Finished || st.RunErr != "":
		return fail(e, http.StatusConflict, codeNotSigned, nil)
	}
	envelope, err := s.Envelopes.Envelope(r.Context(), id)
	switch {
	case errors.Is(err, approval.ErrNoEnvelope):
		return fail(e, http.StatusNotFound, codeNoEnvelope, nil)
	case err != nil:
		return fail(e, http.StatusServiceUnavailable, codeStoreUnavailable, err)
	}
	if err := s.checkEnvelope(id, envelope); err != nil {
		if verr, ok := errors.AsType[*signature.VerifyError](err); ok && verr.Code == codeExpired {
			return fail(e, http.StatusGone, codeExpired, nil)
		}
		return fail(e, http.StatusNotFound, codeNoEnvelope, err)
	}
	e.outcome = "read"
	return http.StatusOK, jsontext.Value(envelope)
}

// checkEnvelope는 저장된 문서가 이 게이트가 서명한 그 제안의 것이고 지금 정의에서도 게시기가 실행하는 액션인지 본다.
func (s *server) checkEnvelope(id string, envelope []byte) error {
	got, err := s.verifier.Verify(envelope, s.Now())
	if err != nil {
		return err
	}
	if got.Payload.ProposalID != id {
		return errors.New("저장된 승인 문서가 다른 제안의 것")
	}
	if !s.Files.publisher[got.Payload.Action] {
		return fmt.Errorf("게시기가 실행하지 않는 액션 %q의 승인 문서", got.Payload.Action)
	}
	return nil
}

// SweepEnvelopes는 ctx가 끝날 때까지 기한이 지난 승인 문서를 지운다. 시작할 때와 1분마다 한 차례씩 돈다.
func SweepEnvelopes(ctx context.Context, s approval.EnvelopeStore, log *slog.Logger) {
	tick := time.NewTicker(envelopeSweep)
	defer tick.Stop()
	for {
		deleteExpired(ctx, s, log, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func deleteExpired(ctx context.Context, s approval.EnvelopeStore, log *slog.Logger, now time.Time) {
	n, err := s.DeleteEnvelopes(ctx, now.Add(-envelopeGrace))
	switch {
	case err != nil && ctx.Err() == nil:
		log.Error("기한이 지난 승인 문서를 지우지 못함. 다시 지움", "err", err.Error())
	case n > 0:
		log.Info("기한이 지난 승인 문서를 지움", "count", n)
	}
}
