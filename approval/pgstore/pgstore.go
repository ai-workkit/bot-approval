// Package pgstore는 approval.StateStore를 Postgres로 구현한다. 선점이 DB에 남아 프로세스가 재시작돼도
// 다시 실행되지 않고, 프로세스가 여럿이어도 제안 행 잠금으로 선점은 한 번만 일어난다.
//
// 표는 저장소의 migrations/ SQL을 마이그레이션 역할로 먼저 적용해 만든다. 이 패키지는 DDL을 실행하지 않는다.
package pgstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ai-workkit/bot-approval/approval"
)

// Store는 Postgres에 승인 상태를 둔다. 제안 내용은 담지 않는다.
type Store struct{ pool *pgxpool.Pool }

var (
	_ approval.StateStore    = (*Store)(nil)
	_ approval.EnvelopeStore = (*Store)(nil)
)

// Open은 connString(URL 또는 key=value 형식)으로 연결 풀을 열고 표가 있는지 확인한다.
func Open(ctx context.Context, connString string) (*Store, error) {
	pool, err := pgxpool.New(ctx, connString)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, "SELECT p.card_sha256, p.content_sha256, p.decisions_done, p.rejected_reason, a.role_at_decision FROM approval_proposals p, approval_approvers a LIMIT 0"); err != nil {
		pool.Close()
		return nil, fmt.Errorf("제안 표를 읽을 수 없음(연결과 migrations 적용 확인): %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close는 연결 풀을 닫는다.
func (s *Store) Close() { s.pool.Close() }

// inTx는 read committed 트랜잭션에서 f를 돌리고, 오류가 없으면 커밋한다.
// 서버 기본 격리 수준이 더 높으면 잠금을 기다린 쪽이 직렬화 오류를 받으므로 수준을 고정한다.
func (s *Store) inTx(ctx context.Context, f func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, f)
}

// lock은 제안 행을 트랜잭션 끝까지 잠그고 상태를 읽는다. 같은 제안의 승인과 거절은 여기서 줄을 서고,
// 잠금 뒤의 문장은 앞 트랜잭션이 커밋한 값을 본다.
func lock(ctx context.Context, tx pgx.Tx, id string) (required int, claimed, rejected bool, err error) {
	err = tx.QueryRow(ctx,
		"SELECT required, claimed_at <> 0, rejected_at <> 0 FROM approval_proposals WHERE id=$1 FOR UPDATE", id).
		Scan(&required, &claimed, &rejected)
	if errors.Is(err, pgx.ErrNoRows) {
		err = approval.ErrUnknownProposal
	}
	return required, claimed, rejected, err
}

func (s *Store) Create(ctx context.Context, st approval.State) error {
	tag, err := s.pool.Exec(ctx, `INSERT INTO approval_proposals
(id, expires_at, required, created_at, card_sha256, content_sha256)
VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (id) DO NOTHING`,
		st.ID, st.ExpiresAt.UnixNano(), st.Required, time.Now().UnixNano(), st.CardSHA256, st.ContentSHA256)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return approval.ErrDuplicateProposal
	}
	return nil
}

// Get은 한 문장으로 읽어 승인 상태와 승인자 목록이 같은 시점의 값이 되게 한다.
func (s *Store) Get(ctx context.Context, id string) (approval.State, error) {
	var st approval.State
	var expires, rejectedAt, claimedAt, finishedAt, failedAt int64
	var approvedAt []int64
	err := s.pool.QueryRow(ctx, `SELECT id, expires_at, required, card_sha256, content_sha256,
rejected_by, rejected_role, rejected_reason, rejected_at, claimed_at, finished_at, run_err, delivery_failed_at, decisions_done,
ARRAY(SELECT approver FROM approval_approvers WHERE proposal_id = p.id ORDER BY seq),
ARRAY(SELECT role_at_decision FROM approval_approvers WHERE proposal_id = p.id ORDER BY seq),
ARRAY(SELECT approved_at FROM approval_approvers WHERE proposal_id = p.id ORDER BY seq)
FROM approval_proposals p WHERE id=$1`, id).Scan(&st.ID, &expires, &st.Required, &st.CardSHA256, &st.ContentSHA256,
		&st.RejectedBy, &st.RejectedRole, &st.RejectedReason, &rejectedAt, &claimedAt, &finishedAt, &st.RunErr, &failedAt, &st.DecisionsDone,
		&st.Approvers, &st.Roles, &approvedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return approval.State{}, approval.ErrUnknownProposal
	}
	if err != nil {
		return approval.State{}, err
	}
	st.ExpiresAt = time.Unix(0, expires).UTC()
	st.Rejected, st.Claimed, st.Finished = rejectedAt != 0, claimedAt != 0, finishedAt != 0
	st.RejectedAt, st.FinishedAt, st.DeliveryFailedAt = happened(rejectedAt), happened(finishedAt), happened(failedAt)
	for _, at := range approvedAt {
		st.ApprovedAt = append(st.ApprovedAt, happened(at))
	}
	return st, nil
}

// happened는 저장한 시각이다. 0은 일어나지 않은 일이라 제로값이다.
func happened(nano int64) time.Time {
	if nano == 0 {
		return time.Time{}
	}
	return time.Unix(0, nano).UTC()
}

func (s *Store) AddApproval(ctx context.Context, id, approver, role string, at time.Time) (int, bool, error) {
	var approvals int
	var claim bool
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		required, claimed, rejected, err := lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM approval_approvers WHERE proposal_id=$1", id).Scan(&approvals); err != nil {
			return err
		}
		switch {
		case claimed:
			return approval.ErrAlreadyExecuted
		case rejected:
			return approval.ErrRejected
		}
		tag, err := tx.Exec(ctx, `INSERT INTO approval_approvers (proposal_id, approver, approved_at, seq, role_at_decision)
VALUES ($1,$2,$3,$4,$5) ON CONFLICT (proposal_id, approver) DO NOTHING`, id, approver, at.UnixNano(), approvals+1, role)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return approval.ErrDuplicateClick
		}
		approvals++
		if approvals < required {
			return nil
		}
		claim = true
		_, err = tx.Exec(ctx, "UPDATE approval_proposals SET claimed_at=$2 WHERE id=$1", id, at.UnixNano())
		return err
	})
	if err != nil {
		// 커밋 실패면 선점이 DB에 남았는지 알 수 없다. 실행하지 않는 쪽으로 false를 돌려준다.
		return approvals, false, err
	}
	return approvals, claim, nil
}

func (s *Store) Reject(ctx context.Context, id, approver, role, reason string, at time.Time) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		_, claimed, rejected, err := lock(ctx, tx, id)
		switch {
		case err != nil:
			return err
		case claimed:
			return approval.ErrAlreadyExecuted
		case rejected:
			return nil
		}
		_, err = tx.Exec(ctx, "UPDATE approval_proposals SET rejected_by=$2, rejected_role=$3, rejected_at=$4 WHERE id=$1",
			id, approver, role, at.UnixNano())
		if err != nil || reason == "" {
			return err // 이유가 없으면 rejected_reason의 권한이 없는 역할도 거절을 적는다
		}
		_, err = tx.Exec(ctx, "UPDATE approval_proposals SET rejected_reason=$2 WHERE id=$1", id, reason)
		return err
	})
}

func (s *Store) PrepareRejectReasons(ctx context.Context) error {
	var ok bool
	if err := s.pool.QueryRow(ctx, "SELECT has_column_privilege('approval_proposals', 'rejected_reason', 'UPDATE')").Scan(&ok); err != nil {
		return fmt.Errorf("거절 이유 열을 읽을 수 없음(0008 적용 확인): %w", err)
	}
	if !ok {
		return errors.New("approval_proposals의 rejected_reason을 고칠 권한이 필요함")
	}
	return nil
}

// finishError는 결과를 적지 못한 제안이 없는 제안인지, 적을 수 없는 상태인지 가린다.
func (s *Store) finishError(ctx context.Context, id string) error {
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	return fmt.Errorf("선점 전이거나 이미 결과가 있음: %s", id)
}

// Finish는 조건부 갱신 한 문장이라 동시에 불려도 한 번만 성공한다.
func (s *Store) Finish(ctx context.Context, id string, runErr error, at time.Time) error {
	var msg string
	if runErr != nil {
		// text 열은 NUL과 잘못된 UTF-8을 받지 않는다. 오류 문구 때문에 결과 기록이 실패하면 안 된다.
		msg = strings.ReplaceAll(strings.ToValidUTF8(runErr.Error(), "\uFFFD"), "\x00", "\uFFFD")
	}
	tag, err := s.pool.Exec(ctx,
		"UPDATE approval_proposals SET finished_at=$2, run_err=$3 WHERE id=$1 AND claimed_at<>0 AND finished_at=0",
		id, at.UnixNano(), msg)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return s.finishError(ctx, id)
}

func (s *Store) PrepareEnvelopes(ctx context.Context) error {
	var ok bool
	if err := s.pool.QueryRow(ctx, `SELECT has_table_privilege('approval_envelopes', 'SELECT')
AND has_table_privilege('approval_envelopes', 'INSERT') AND has_table_privilege('approval_envelopes', 'DELETE')`).Scan(&ok); err != nil {
		return fmt.Errorf("승인 문서 테이블을 읽을 수 없음(0007 적용 확인): %w", err)
	}
	if !ok {
		return errors.New("approval_envelopes의 SELECT, INSERT, DELETE 권한이 모두 필요함")
	}
	return nil
}

// FinishSigned는 한 문장이라 상태와 문서 가운데 하나만 남을 수 없다.
func (s *Store) FinishSigned(ctx context.Context, id string, envelope []byte, at time.Time) error {
	tag, err := s.pool.Exec(ctx, `WITH signed AS (
    UPDATE approval_proposals SET finished_at=$2, run_err='' WHERE id=$1 AND claimed_at<>0 AND finished_at=0 RETURNING id)
INSERT INTO approval_envelopes (proposal_id, envelope) SELECT id, $3 FROM signed`, id, at.UnixNano(), envelope)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return s.finishError(ctx, id)
}

func (s *Store) Envelope(ctx context.Context, id string) ([]byte, error) {
	var envelope []byte
	err := s.pool.QueryRow(ctx, "SELECT envelope FROM approval_envelopes WHERE proposal_id=$1", id).Scan(&envelope)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, approval.ErrNoEnvelope
	}
	return envelope, err
}

func (s *Store) DeleteEnvelopes(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM approval_envelopes e USING approval_proposals p
WHERE p.id = e.proposal_id AND p.expires_at < $1`, before.UnixNano())
	return tag.RowsAffected(), err
}

func (s *Store) FailDelivery(ctx context.Context, id string, at time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE approval_proposals SET delivery_failed_at=$2
WHERE id=$1 AND finished_at<>0 AND run_err='' AND delivery_failed_at=0`, id, at.UnixNano())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	return fmt.Errorf("서명 전이거나 이미 전달 실패를 적음: %s", id)
}

// 선점한 제안의 승인 수는 required와 같아 승인자를 세지 않는다. 끝난 제안이 쌓여도 한 번 훑는 데 그친다.
func (s *Store) UnsentDecisions(ctx context.Context, after string, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id FROM approval_proposals p
WHERE id > $1 AND decisions_done < (rejected_at<>0)::int + (finished_at<>0)::int + (delivery_failed_at<>0)::int
    + CASE WHEN claimed_at<>0 THEN required ELSE (SELECT count(*) FROM approval_approvers WHERE proposal_id = p.id) END
ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// FinishDecision은 바로 앞까지 보낸 제안만 고친다. 같은 결정을 보낸 프로세스가 둘이어도 한 번만 센다.
func (s *Store) FinishDecision(ctx context.Context, id string, seq int, refusal string) error {
	_, err := s.pool.Exec(ctx, `UPDATE approval_proposals
SET decisions_done=$2, decision_refusal=CASE WHEN $3='' THEN decision_refusal ELSE $3 END
WHERE id=$1 AND decisions_done=$2-1`, id, seq, refusal)
	return err
}
