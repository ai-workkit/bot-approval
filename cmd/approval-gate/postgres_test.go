//go:build integration

package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ai-workkit/bot-approval/internal/pgtest"
	"github.com/ai-workkit/bot-approval/internal/service"
)

func TestMain(m *testing.M) {
	os.Exit(pgtest.Run(m))
}

// 같은 DB를 보는 실행 파일 둘에 마지막 승인 클릭을 동시에 보내도 승인 문서는 하나다.
func TestPostgres_ProposeApproveSign(t *testing.T) {
	h := newHarness(t)
	delete(h.env, "APPROVAL_SQLITE_PATH")
	h.env["APPROVAL_STORE"] = "postgres"
	h.env["APPROVAL_SEND_DECISIONS"] = "true"
	h.env["APPROVAL_DATABASE_URL_ENV"] = "TEST_DATABASE_URL"
	h.env["TEST_DATABASE_URL"] = pgtest.NewDB(t)
	other := maps.Clone(h.env)
	other["APPROVAL_OUTBOX_DIR"] = newOutbox(t)

	a, b := h.start(h.env), h.start(other)
	code, body := a.propose()
	if code != 201 {
		t.Fatalf("접수 %d %s\n%s", code, body, a.log)
	}
	value := buttonValue(t, body)
	code, got := b.approve(alice, value)
	want(t, code, got, 200, `{"outcome":"recorded","code":"","approvals":1,"required":2}`)

	bodies := []string{h.approveBody(bob, value), h.approveBody(dave, value)}
	results := make(chan string, 2)
	for i, p := range []*process{a, b} {
		go func() {
			_, got, err := p.send(service.CallerRuntime, "/v1/interactions", bodies[i])
			if err != nil {
				got = err.Error()
			}
			results <- got
		}()
	}
	outcomes := []string{<-results, <-results}
	slices.Sort(outcomes)
	wantOutcomes := []string{
		`{"outcome":"refused","code":"already_executed","approvals":2,"required":2}`,
		`{"outcome":"signed","code":"","approvals":2,"required":2}`,
	}
	// 진 쪽이 게이트의 첫 읽기에서 걸리는지 저장소에서 걸리는지에 따라 approvals가 다를 수 있다.
	lost := `{"outcome":"refused","code":"already_executed","approvals":1,"required":2}`
	if outcomes[0] == lost {
		outcomes[0] = wantOutcomes[0]
	}
	if !slices.Equal(outcomes, wantOutcomes) {
		t.Fatalf("결과 %v\n%s\n%s", outcomes, a.log, b.log)
	}
	docs := append(documents(t, h.outbox), documents(t, other["APPROVAL_OUTBOX_DIR"])...)
	if len(docs) != 1 {
		t.Fatalf("문서 %d개", len(docs))
	}
	h.verify(docs[0])
	// 둘이 같은 결정을 보낼 수 있다. 빠진 결정은 없어야 한다.
	deadline := time.Now().Add(20 * time.Second)
	for !slices.Contains(h.decided(3), "signed") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	a.stop()
	b.stop()
	approvals := 0
	for _, d := range slices.Compact(slices.Sorted(slices.Values(h.decided(3)))) {
		if strings.HasPrefix(d, "approval ") {
			approvals++
		}
	}
	if !slices.Contains(h.decided(3), "signed") || approvals != 2 {
		t.Fatalf("결정 %v\n%s\n%s", h.decided(3), a.log, b.log)
	}
}

// 켜면 시작할 때 기한이 지난 문서를 지운다. 살아 있는 제안의 문서는 남긴다.
func TestPostgres_SweepsExpiredEnvelopes(t *testing.T) {
	h := newHarness(t)
	delete(h.env, "APPROVAL_SQLITE_PATH")
	dsn := pgtest.NewDB(t)
	maps.Copy(h.env, map[string]string{
		"APPROVAL_STORE": "postgres", "APPROVAL_ENVELOPE_API": "true",
		"APPROVAL_DATABASE_URL_ENV": "TEST_DATABASE_URL", "TEST_DATABASE_URL": dsn,
	})
	for id, expires := range map[string]time.Time{"old": time.Now().Add(-time.Hour), "live": time.Now().Add(time.Hour)} {
		pgtest.Exec(t, dsn, fmt.Sprintf(`INSERT INTO approval_proposals (id, expires_at, required, created_at, card_sha256, content_sha256)
VALUES ('%[1]s', %[2]d, 1, 1, '', ''); INSERT INTO approval_envelopes VALUES ('%[1]s', '%[1]s')`, id, expires.UnixNano()))
	}
	p := h.start(h.env)
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background()) //nolint:errcheck // 테스트 보조
	var left string
	for deadline := time.Now().Add(20 * time.Second); left != "live"; time.Sleep(20 * time.Millisecond) {
		if err := conn.QueryRow(t.Context(), "SELECT string_agg(proposal_id, ' ' ORDER BY proposal_id) FROM approval_envelopes").Scan(&left); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("남은 문서 %q\n%s", left, p.log)
		}
	}
	p.stop()
}
