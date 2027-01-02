//go:build integration

package pgstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/approval/storetest"
	"github.com/ai-workkit/bot-approval/internal/pgtest"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
)

// TestMain은 이 테스트 실행만 쓰는 Postgres 컨테이너를 띄운다.
func TestMain(m *testing.M) {
	os.Exit(pgtest.Run(m))
}

var (
	exec1   = pgtest.Exec
	emptyDB = pgtest.EmptyDB
	newDB   = pgtest.NewDB
)

func open(t *testing.T, dsn string) *Store {
	t.Helper()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestStoreContract(t *testing.T) {
	storetest.Run(t, func(t *testing.T) approval.Store {
		return storetest.Join(t, open(t, newDB(t)), storetest.NewContents())
	})
}

func TestDecisionContract(t *testing.T) {
	storetest.RunDecisions(t, func(t *testing.T) approval.StateStore { return open(t, newDB(t)) })
}

func prop(id string, required int) approval.Proposal {
	return approval.Proposal{
		ID: id, Action: "block_ip", Target: "203.0.113.10", Reason: "rate", RequestedBy: "dev",
		BoundSHA: "abc", ExpiresAt: t0.Add(time.Hour), Required: required,
		TraceParent: "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
	}
}

// gateOn은 s와 제안 원본 c로 게이트를 만들고, Run 호출 횟수를 runs에 센다.
func gateOn(t *testing.T, s *Store, c *storetest.Contents, runs *atomic.Int32) *approval.Gate {
	t.Helper()
	g := approval.New(storetest.Join(t, s, c), func() time.Time { return t0 })
	g.Register("block_ip", approval.Handler{
		Approvers: func(string) bool { return true },
		Run:       func(context.Context, string) error { runs.Add(1); return nil },
	})
	return g
}

func TestRestart_ClaimedNotRerun(t *testing.T) {
	dsn := newDB(t)
	var runs atomic.Int32
	c := storetest.NewContents()
	s1 := open(t, dsn)
	g := gateOn(t, s1, c, &runs)
	if err := g.Propose(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	if res, err := g.Approve(ctx, "p1", "lead-a", "abc"); err != nil || !res.Executed {
		t.Fatalf("첫 승인: %+v %v", res, err)
	}
	s1.Close()

	g2 := gateOn(t, open(t, dsn), c, &runs)
	if _, err := g2.Approve(ctx, "p1", "lead-b", "abc"); !errors.Is(err, approval.ErrAlreadyExecuted) {
		t.Fatalf("재시작 뒤 승인: %v", err)
	}
	if runs.Load() != 1 {
		t.Fatalf("Run %d회", runs.Load())
	}
}

func TestRestart_ClaimedButUnfinished(t *testing.T) {
	dsn := newDB(t)
	s1 := open(t, dsn)
	c := storetest.NewContents()
	if err := storetest.Join(t, s1, c).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := s1.AddApproval(ctx, "p1", "lead-a", "", t0); err != nil || !claimed {
		t.Fatalf("선점: %v %v", claimed, err)
	}
	s1.Close() // Finish 없이 죽은 프로세스를 흉내 낸다

	var runs atomic.Int32
	g := gateOn(t, open(t, dsn), c, &runs)
	if _, err := g.Approve(ctx, "p1", "lead-b", "abc"); !errors.Is(err, approval.ErrAlreadyExecuted) {
		t.Fatalf("선점만 된 제안: %v", err)
	}
	if runs.Load() != 0 {
		t.Fatalf("Run %d회", runs.Load())
	}
}

func TestRestart_PendingKeepsApprovals(t *testing.T) {
	dsn := newDB(t)
	var runs atomic.Int32
	c := storetest.NewContents()
	s1 := open(t, dsn)
	g1 := gateOn(t, s1, c, &runs)
	if err := g1.Propose(ctx, prop("p1", 2)); err != nil {
		t.Fatal(err)
	}
	if res, err := g1.Approve(ctx, "p1", "lead-a", "abc"); err != nil || res.Approvals != 1 || res.Executed {
		t.Fatalf("첫 승인: %+v %v", res, err)
	}
	s1.Close()

	g2 := gateOn(t, open(t, dsn), c, &runs)
	if _, err := g2.Approve(ctx, "p1", "lead-a", "abc"); !errors.Is(err, approval.ErrDuplicateClick) {
		t.Fatalf("같은 승인자: %v", err)
	}
	if res, err := g2.Approve(ctx, "p1", "lead-b", "abc"); err != nil || !res.Executed {
		t.Fatalf("둘째 승인자: %+v %v", res, err)
	}
	if runs.Load() != 1 {
		t.Fatalf("Run %d회", runs.Load())
	}
}

// 풀 둘은 프로세스 둘을 흉내 낸다.
func TestTwoPools_ClickRunsOnce(t *testing.T) {
	dsn := newDB(t)
	var runs atomic.Int32
	c := storetest.NewContents()
	gates := []*approval.Gate{gateOn(t, open(t, dsn), c, &runs), gateOn(t, open(t, dsn), c, &runs)}
	if err := gates[0].Propose(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	const n = 16
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := gates[i%2].Approve(ctx, "p1", fmt.Sprintf("lead-%d", i), "abc")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, approval.ErrAlreadyExecuted) {
			t.Errorf("예상 밖 오류: %v", err)
		}
	}
	if runs.Load() != 1 {
		t.Fatalf("Run %d회", runs.Load())
	}
}

// gateVotes는 승인 행 삽입을 권고 잠금 뒤에 세워, overlap이 두 요청을 반드시 겹치게 한다.
func gateVotes(t *testing.T, dsn string) {
	t.Helper()
	exec1(t, dsn, `CREATE FUNCTION gate_vote() RETURNS trigger LANGUAGE plpgsql
AS 'BEGIN PERFORM pg_advisory_xact_lock_shared(1); RETURN NEW; END';
CREATE TRIGGER gate_vote BEFORE INSERT ON approval_approvers FOR EACH ROW EXECUTE FUNCTION gate_vote()`)
}

// overlap은 first를 삽입에서 멈춰 둔 채 second를 시작하고, second가 잠금에서 기다리거나 끝난 뒤에 푼다.
// 시간에 기대지 않아 부하가 커도 겹치는 순서가 같다.
func overlap(t *testing.T, dsn string, first, second func()) {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // 테스트 보조. 닫으면 권고 잠금도 풀린다
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(1)"); err != nil {
		t.Fatal(err)
	}
	start := func(f func()) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			f()
		}()
		return done
	}
	// await는 이 DB에서 잠금을 기다리는 접속이 n개가 되거나 done이 닫힐 때까지 기다린다.
	await := func(n int, done <-chan struct{}) {
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
			select {
			case <-done:
				return
			default:
			}
			var waiting int
			if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting >= n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("잠금 대기 %d개, 기대 %d개", waiting, n)
			}
		}
	}
	d1 := start(first)
	await(1, d1)
	d2 := start(second)
	await(2, d2)
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock(1)"); err != nil {
		t.Fatal(err)
	}
	<-d1
	<-d2
}

func TestOverlap_SecondApprovalWaits(t *testing.T) {
	for _, required := range []int{1, 2} {
		t.Run(fmt.Sprintf("required%d", required), func(t *testing.T) {
			dsn := newDB(t)
			s := open(t, dsn)
			if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", required)); err != nil {
				t.Fatal(err)
			}
			gateVotes(t, dsn)
			var c1, c2 bool
			var err1, err2 error
			overlap(t, dsn,
				func() { _, c1, err1 = s.AddApproval(ctx, "p1", "lead-a", "", t0) },
				func() { _, c2, err2 = s.AddApproval(ctx, "p1", "lead-b", "", t0) })
			if err1 != nil {
				t.Fatal(err1)
			}
			if required == 1 {
				if !c1 || c2 || !errors.Is(err2, approval.ErrAlreadyExecuted) {
					t.Fatalf("선점 %v %v, 둘째 오류 %v", c1, c2, err2)
				}
			} else if c1 || !c2 || err2 != nil {
				t.Fatalf("선점 %v %v, 둘째 오류 %v", c1, c2, err2)
			}
		})
	}
}

func TestOverlap_RejectWaitsForClaim(t *testing.T) {
	dsn := newDB(t)
	s := open(t, dsn)
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	gateVotes(t, dsn)
	var err1, err2 error
	overlap(t, dsn,
		func() { _, _, err1 = s.AddApproval(ctx, "p1", "lead-a", "", t0) },
		func() { err2 = s.Reject(ctx, "p1", "lead-b", "", "", t0) })
	if err1 != nil || !errors.Is(err2, approval.ErrAlreadyExecuted) {
		t.Fatalf("승인 %v, 겹친 거절 %v", err1, err2)
	}
}

// 서버나 접속의 기본 격리 수준이 높아도 잠금을 기다린 쪽이 직렬화 오류를 받지 않아야 한다.
func TestOverlap_SerializableDefault(t *testing.T) {
	dsn := newDB(t)
	s := open(t, dsn+"&default_transaction_isolation=serializable")
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	gateVotes(t, dsn)
	var err1, err2 error
	overlap(t, dsn,
		func() { _, _, err1 = s.AddApproval(ctx, "p1", "lead-a", "", t0) },
		func() { _, _, err2 = s.AddApproval(ctx, "p1", "lead-b", "", t0) })
	if err1 != nil || !errors.Is(err2, approval.ErrAlreadyExecuted) {
		t.Fatalf("첫 승인 %v, 둘째 승인 %v", err1, err2)
	}
}

func TestFinish_UnstorableErrorText(t *testing.T) {
	s := open(t, newDB(t))
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddApproval(ctx, "p1", "lead-a", "", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, "p1", errors.New("exit\x00\xff실패"), t0); err != nil {
		t.Fatal(err)
	}
	rec, err := s.Get(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Finished || rec.RunErr != "exit\uFFFD\uFFFD실패" {
		t.Fatalf("Finished=%v RunErr=%q", rec.Finished, rec.RunErr)
	}
}

func TestTimeRoundTrip(t *testing.T) {
	s := open(t, newDB(t))
	p := prop("p1", 1)
	p.ExpiresAt = time.Date(2026, 12, 22, 10, 11, 12, 123456789, time.UTC)
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	rec, err := s.Get(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if !rec.ExpiresAt.Equal(p.ExpiresAt) {
		t.Fatalf("%v != %v", rec.ExpiresAt, p.ExpiresAt)
	}
}

func TestOpen_WithoutMigrations(t *testing.T) {
	s, err := Open(ctx, emptyDB(t))
	if err == nil {
		s.Close()
		t.Fatal("표 없는 DB를 받음")
	}
	if !strings.Contains(err.Error(), "migrations") {
		t.Fatalf("오류 %v", err)
	}
}

// 0002를 빠뜨린 DB에서는 시작하지 않는다.
func TestOpen_WithoutCardColumn(t *testing.T) {
	dsn := emptyDB(t)
	sql, err := os.ReadFile("../../migrations/0001_approval_proposals.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec1(t, dsn, string(sql))
	s, err := Open(ctx, dsn)
	if err == nil {
		s.Close()
		t.Fatal("card_sha256 열 없는 DB를 받음")
	}
	if !strings.Contains(err.Error(), "migrations") {
		t.Fatalf("오류 %v", err)
	}
}

func TestSchema_RequiredZero(t *testing.T) {
	s := open(t, newDB(t))
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", 0)); err == nil {
		t.Fatal("Required 0을 받음")
	}
}

func apply(t *testing.T, dsn string, names ...string) {
	t.Helper()
	for _, name := range names {
		sql, err := os.ReadFile("../../migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		exec1(t, dsn, string(sql))
	}
}

// 0003이 빠진 DB에서는 시작하지 않는다.
func TestOpen_WithoutContentHash(t *testing.T) {
	dsn := emptyDB(t)
	apply(t, dsn, "0001_approval_proposals.sql", "0002_approval_card.sql")
	s, err := Open(ctx, dsn)
	if err == nil {
		s.Close()
		t.Fatal("content_sha256 열 없는 DB를 받음")
	}
	if !strings.Contains(err.Error(), "migrations") {
		t.Fatalf("오류 %v", err)
	}
}

// 0004를 뺀 DB에서 새 코드가 돌고, 0003 전에 만든 제안은 0004 뒤에도 승인되지 않는다.
func TestMigrations_OldRowIsRefused(t *testing.T) {
	dsn := emptyDB(t)
	apply(t, dsn, "0001_approval_proposals.sql", "0002_approval_card.sql")
	old := prop("old", 1)
	exec1(t, dsn, fmt.Sprintf(`INSERT INTO approval_proposals
(id, action, target, reason, requested_by, bound_sha, expires_at, required, trace_parent, created_at)
VALUES ('old', '%s', '%s', '%s', '%s', '%s', %d, 1, '%s', 1)`,
		old.Action, old.Target, old.Reason, old.RequestedBy, old.BoundSHA, old.ExpiresAt.UnixNano(), old.TraceParent))
	apply(t, dsn, "0003_approval_content_hash.sql", "0005_approval_role.sql", "0006_approval_decisions.sql", "0008_approval_reject_reason.sql")

	s := open(t, dsn)
	c := storetest.NewContents()
	c.Put(old) // 원본에 같은 내용이 있어도 해시를 저장하지 않은 행은 승인되지 않는다
	var runs atomic.Int32
	g := gateOn(t, s, c, &runs)
	if err := g.Propose(ctx, prop("new", 1)); err != nil {
		t.Fatal(err)
	}
	if res, err := g.Approve(ctx, "new", "lead-a", "abc"); err != nil || !res.Executed {
		t.Fatalf("0004를 뺀 DB의 승인: %+v %v", res, err)
	}
	apply(t, dsn, "0004_drop_proposal_content.sql")
	if _, err := g.Approve(ctx, "old", "lead-a", "abc"); !errors.Is(err, approval.ErrProposalChanged) {
		t.Fatalf("옛 행 승인: %v", err)
	}
	if rec, err := s.Get(ctx, "old"); err != nil || len(rec.Approvers) != 0 || rec.Claimed || runs.Load() != 1 {
		t.Fatalf("옛 행이 바뀜: %+v %v, Run %d회", rec, err, runs.Load())
	}
}

// 0005가 빠진 DB에서는 시작하지 않는다. 역할을 적지 못한 채 승인을 받지 않는다.
func TestOpen_WithoutRoleColumn(t *testing.T) {
	dsn := emptyDB(t)
	apply(t, dsn, "0001_approval_proposals.sql", "0002_approval_card.sql", "0003_approval_content_hash.sql", "0004_drop_proposal_content.sql")
	s, err := Open(ctx, dsn)
	if err == nil {
		s.Close()
		t.Fatal("role_at_decision 열 없는 DB를 받음")
	}
	if !strings.Contains(err.Error(), "migrations") {
		t.Fatalf("오류 %v", err)
	}
}

// 0006이 빠진 DB에서는 시작하지 않는다. 보낸 결정을 세지 못한 채 승인을 받지 않는다.
func TestOpen_WithoutDecisionColumns(t *testing.T) {
	dsn := emptyDB(t)
	apply(t, dsn, "0001_approval_proposals.sql", "0002_approval_card.sql", "0003_approval_content_hash.sql", "0004_drop_proposal_content.sql", "0005_approval_role.sql")
	s, err := Open(ctx, dsn)
	if err == nil {
		s.Close()
		t.Fatal("decisions_done 열 없는 DB를 받음")
	}
	if !strings.Contains(err.Error(), "migrations") {
		t.Fatalf("오류 %v", err)
	}
}

// README에 적은 서비스 역할의 권한만으로 저장소의 모든 동작이 된다.
func TestServiceRole_DocumentedGrants(t *testing.T) {
	storetest.RunDecisions(t, func(t *testing.T) approval.StateStore {
		dsn := newDB(t)
		exec1(t, dsn, `DO $$ BEGIN CREATE ROLE gate_test LOGIN PASSWORD 'gate'; EXCEPTION WHEN duplicate_object THEN NULL; END $$;
GRANT SELECT, INSERT ON approval_proposals, approval_approvers TO gate_test;
GRANT UPDATE (rejected_by, rejected_role, rejected_reason, rejected_at, claimed_at, finished_at, run_err, delivery_failed_at, decisions_done, decision_refusal)
    ON approval_proposals TO gate_test`)
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.User, cfg.ConnConfig.Password = "gate_test", "gate"
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return &Store{pool: pool}
	})
}

// query는 글자 한 열짜리 질의의 결과를 모은다.
func query(t *testing.T, dsn, sql string) []string {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck // 테스트 보조
	rows, err := conn.Query(ctx, sql)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSchema_StateColumnsOnly(t *testing.T) {
	got := query(t, newDB(t), `SELECT column_name::text FROM information_schema.columns
WHERE table_name = 'approval_proposals'`)
	slices.Sort(got)
	want := []string{
		"card_sha256", "claimed_at", "content_sha256", "created_at", "decision_refusal", "decisions_done",
		"delivery_failed_at", "expires_at", "finished_at",
		"id", "rejected_at", "rejected_by", "rejected_reason", "rejected_role", "required", "run_err",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("열 %v", got)
	}
}

func TestStore_KeepsNoContent(t *testing.T) {
	dsn := newDB(t)
	p, marks := storetest.Marked(t0.Add(time.Hour))
	g := approval.New(storetest.Join(t, open(t, dsn), storetest.NewContents()), func() time.Time { return t0 })
	var runs atomic.Int32
	g.Register(p.Action, approval.Handler{
		Approvers: func(string) bool { return true },
		Run:       func(context.Context, string) error { runs.Add(1); return nil },
	})
	if err := g.Propose(ctx, p); err != nil {
		t.Fatal(err)
	}
	if res, err := g.Approve(ctx, p.ID, "lead-a", p.BoundSHA); err != nil || !res.Executed {
		t.Fatalf("승인: %+v %v", res, err)
	}
	rows := query(t, dsn, `SELECT row_to_json(p)::text FROM approval_proposals p
UNION ALL SELECT row_to_json(a)::text FROM approval_approvers a`)
	if len(rows) != 2 {
		t.Fatalf("행 %d개", len(rows))
	}
	for _, row := range rows {
		for _, m := range marks {
			if strings.Contains(row, m) {
				t.Errorf("행에 제안 내용이 있음: %s", row)
			}
		}
	}
}

// failCommit은 승인 행 삽입은 성공하고 COMMIT이 오류로 끝나게 한다.
func failCommit(t *testing.T, dsn string) {
	t.Helper()
	exec1(t, dsn, `CREATE FUNCTION fail_commit() RETURNS trigger LANGUAGE plpgsql
AS 'BEGIN RAISE EXCEPTION ''commit refused''; END';
CREATE CONSTRAINT TRIGGER fail_commit AFTER INSERT ON approval_approvers
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION fail_commit()`)
}

func TestCommitRejected_NotRun(t *testing.T) {
	dsn := newDB(t)
	var runs atomic.Int32
	g := gateOn(t, open(t, dsn), storetest.NewContents(), &runs)
	if err := g.Propose(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	failCommit(t, dsn)
	res, err := g.Approve(ctx, "p1", "lead-a", "abc")
	if runs.Load() != 0 {
		t.Fatalf("Run %d회", runs.Load())
	}
	if err == nil || !strings.Contains(err.Error(), "commit refused") || res.Executed {
		t.Fatalf("커밋 거부: %+v %v", res, err)
	}
	exec1(t, dsn, "DROP TRIGGER fail_commit ON approval_approvers")
	if res, err := g.Approve(ctx, "p1", "lead-a", "abc"); err != nil || !res.Executed || runs.Load() != 1 {
		t.Fatalf("다시 누름: %+v %v, Run %d회", res, err, runs.Load())
	}
}

func TestCommitRejected_ReportsNotClaimed(t *testing.T) {
	dsn := newDB(t)
	s := open(t, dsn)
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	failCommit(t, dsn)
	_, claimed, err := s.AddApproval(ctx, "p1", "lead-a", "", t0)
	if err == nil || claimed {
		t.Fatalf("claimed=%v %v", claimed, err)
	}
}

// lostReply는 첫 commit의 서버 응답을 받은 뒤 연결을 끊는다. 서버는 커밋했고 클라이언트는 모른다.
type lostReply struct {
	net.Conn
	used *atomic.Bool // 한 번만 끊는다
	drop atomic.Bool
}

func (c *lostReply) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("commit\x00")) && c.used.CompareAndSwap(false, true) {
		c.drop.Store(true)
	}
	return c.Conn.Write(b)
}

func (c *lostReply) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if c.drop.Load() {
		return 0, errors.Join(io.ErrUnexpectedEOF, c.Close())
	}
	return n, err
}

func TestCommitReplyLost_NotRun(t *testing.T) {
	dsn := newDB(t)
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var used atomic.Bool
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &lostReply{Conn: conn, used: &used}, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	var runs atomic.Int32
	c := storetest.NewContents()
	g := gateOn(t, &Store{pool: pool}, c, &runs)
	if err := g.Propose(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	res, err := g.Approve(ctx, "p1", "lead-a", "abc")
	if runs.Load() != 0 {
		t.Fatalf("Run %d회", runs.Load())
	}
	// pgx는 끊긴 원인 대신 "conn closed"를 돌려줄 수 있어, 주입이 일어났는지는 used로 본다.
	if err == nil || !used.Load() || res.Executed {
		t.Fatalf("응답 유실: %+v %v, 끊음=%v", res, err, used.Load())
	}
	s := open(t, dsn)
	rec, err := s.Get(ctx, "p1")
	if err != nil || !rec.Claimed || rec.Finished {
		t.Fatalf("상태: %+v %v", rec, err)
	}
	if _, err := gateOn(t, s, c, &runs).Approve(ctx, "p1", "lead-b", "abc"); !errors.Is(err, approval.ErrAlreadyExecuted) {
		t.Fatalf("다음 클릭: %v", err)
	}
	if runs.Load() != 0 {
		t.Fatalf("Run %d회", runs.Load())
	}
}

func openEnvelopes(t *testing.T, dsn string) *Store {
	t.Helper()
	s := open(t, dsn)
	if err := s.PrepareEnvelopes(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEnvelopeContract(t *testing.T) {
	storetest.RunEnvelopes(t, func(t *testing.T) storetest.EnvelopeStates { return openEnvelopes(t, newDB(t)) })
}

// 문서를 쓰지 못하면 서명도 남지 않는다. 두 쓰기가 나뉘어 있으면 서명됨인데 읽을 문서가 없는 제안이 생긴다.
func TestFinishSigned_IsAtomic(t *testing.T) {
	dsn := newDB(t)
	s := openEnvelopes(t, dsn)
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := s.AddApproval(ctx, "p1", "lead-a", "", t0); err != nil || !claimed {
		t.Fatalf("선점: %v %v", claimed, err)
	}
	exec1(t, dsn, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''disk full''; END';
CREATE TRIGGER refuse BEFORE INSERT ON approval_envelopes FOR EACH ROW EXECUTE FUNCTION refuse()`)
	if err := s.FinishSigned(ctx, "p1", []byte("x"), t0); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("쓰기 실패: %v", err)
	}
	if st, err := s.Get(ctx, "p1"); err != nil || st.Finished {
		t.Fatalf("문서 없이 서명이 남음: %+v %v", st, err)
	}
}

// 문서를 저장한 뒤 넘기기 전에 프로세스가 죽어도 다른 접속이 같은 문서를 읽는다.
func TestRestart_EnvelopeStays(t *testing.T) {
	dsn := newDB(t)
	s1 := openEnvelopes(t, dsn)
	if err := storetest.Join(t, s1, storetest.NewContents()).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s1.AddApproval(ctx, "p1", "lead-a", "", t0); err != nil {
		t.Fatal(err)
	}
	if err := s1.FinishSigned(ctx, "p1", []byte("doc"), t0); err != nil {
		t.Fatal(err)
	}
	s1.Close()
	if got, err := openEnvelopes(t, dsn).Envelope(ctx, "p1"); err != nil || string(got) != "doc" {
		t.Fatalf("다시 연 저장소의 문서 %q %v", got, err)
	}
}

const envelopeMigration = 7 // 0007

// 0007이 없어도 끈 채로는 시작하고, 켜면 시작하지 않는다.
func TestPrepareEnvelopes_WithoutTable(t *testing.T) {
	dsn := emptyDB(t)
	files, err := filepath.Glob("../../migrations/*.sql")
	if err != nil || len(files) < envelopeMigration {
		t.Fatalf("파일 %d개 %v", len(files), err)
	}
	for _, f := range slices.Delete(files, envelopeMigration-1, envelopeMigration) {
		apply(t, dsn, filepath.Base(f))
	}
	if err := open(t, dsn).PrepareEnvelopes(ctx); err == nil || !strings.Contains(err.Error(), "0007") {
		t.Fatalf("테이블 없는 DB: %v", err)
	}
}

// openAs는 서비스 역할로 접속한 저장소다. 권한은 README의 표에 grants를 더한 것이다.
func openAs(t *testing.T, dsn, role, grants string) *Store {
	t.Helper()
	exec1(t, dsn, fmt.Sprintf(`DO $$ BEGIN CREATE ROLE %[1]s LOGIN PASSWORD 'gate'; EXCEPTION WHEN duplicate_object THEN NULL; END $$;
GRANT SELECT, INSERT ON approval_proposals, approval_approvers TO %[1]s;
GRANT UPDATE (rejected_by, rejected_role, rejected_at, claimed_at, finished_at, run_err, delivery_failed_at, decisions_done, decision_refusal)
    ON approval_proposals TO %[1]s`, role)+grants)
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User, cfg.ConnConfig.Password = role, "gate"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Store{pool: pool}
}

// README에 적은 권한만으로 문서를 두고 읽고 지운다. 고치는 권한은 필요 없다.
func TestServiceRole_EnvelopeGrants(t *testing.T) {
	storetest.RunEnvelopes(t, func(t *testing.T) storetest.EnvelopeStates {
		s := openAs(t, newDB(t), "gate_envelopes", "; GRANT SELECT, INSERT, DELETE ON approval_envelopes TO gate_envelopes")
		if err := s.PrepareEnvelopes(ctx); err != nil {
			t.Fatal(err)
		}
		return s
	})
}

// 권한이 하나라도 모자라면 켜지 않는다. 클릭이 온 뒤에 알면 그 제안은 이미 선점됐다.
func TestPrepareEnvelopes_MissingGrant(t *testing.T) {
	for i, grants := range []string{"", "SELECT, INSERT", "SELECT, DELETE", "INSERT, DELETE"} {
		role := fmt.Sprintf("gate_partial_%d", i)
		if grants != "" {
			grants = "; GRANT " + grants + " ON approval_envelopes TO " + role
		}
		if err := openAs(t, newDB(t), role, grants).PrepareEnvelopes(ctx); err == nil || !strings.Contains(err.Error(), "권한") {
			t.Errorf("%q만 있는데 켬: %v", grants, err)
		}
	}
}

// 권한을 주기 전에는 켜지 않는다. 끈 채로는 시작하고, 이유 없는 거절은 그대로 적는다.
func TestPrepareRejectReasons_MissingGrant(t *testing.T) {
	dsn := newDB(t)
	s := openAs(t, dsn, "gate_reasons", "")
	if err := s.PrepareRejectReasons(ctx); err == nil || !strings.Contains(err.Error(), "권한") {
		t.Fatalf("권한 없이 켬: %v", err)
	}
	if err := storetest.Join(t, s, storetest.NewContents()).Create(ctx, prop("p1", 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Reject(ctx, "p1", "lead-a", "member", "", t0); err != nil {
		t.Fatalf("이유 없는 거절: %v", err)
	}
	exec1(t, dsn, "GRANT UPDATE (rejected_reason) ON approval_proposals TO gate_reasons")
	if err := s.PrepareRejectReasons(ctx); err != nil {
		t.Fatal(err)
	}
}

// 0008이 빠진 DB에서는 시작하지 않는다.
func TestOpen_WithoutRejectReason(t *testing.T) {
	dsn := emptyDB(t)
	files, err := filepath.Glob("../../migrations/*.sql")
	if err != nil || len(files) < 8 {
		t.Fatalf("파일 %d개 %v", len(files), err)
	}
	for _, f := range files[:7] {
		apply(t, dsn, filepath.Base(f))
	}
	if s, err := Open(ctx, dsn); err == nil {
		s.Close()
		t.Fatal("rejected_reason 열 없는 DB를 받음")
	}
}
