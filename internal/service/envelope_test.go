package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/approval/sqlitestore"
	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/ai-workkit/bot-approval/signature"
)

// publisherFiles는 create_issue의 실행기만 게시기로 바꾼 정의다. 사람이 승인하는 게시기 액션을 흉내 낸다.
func publisherFiles(t *testing.T) Files {
	t.Helper()
	files, err := load(t, swap(t, actionsJSON, `"executor":"guard"`, `"executor":"publisher"`), rulesJSON, usersJSON)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func keep(d *Deps) { d.Envelopes = d.States.(*faultStore) }

func (f *fixture) envelopeRequest(caller, id string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/v1/approvals/"+id+"/envelope", nil)
	reqauth.Sign(r, nil, caller, f.keys[caller], f.now)
	return r
}

func (f *fixture) envelope(id string) (int, string) {
	f.t.Helper()
	return f.serve(f.envelopeRequest(CallerRuntime, id))
}

// signed는 앨리스와 밥이 승인해 서명까지 마친다.
func (f *fixture) signed(id string) {
	f.t.Helper()
	value := f.cardOf(id)
	f.approve(alice, value)
	code, body := f.approve(bob, value)
	want(f.t, code, body, 200, outcome("signed", "", 2, 2))
}

func TestEnvelope_ReturnsStoredDocument(t *testing.T) {
	f := newFixtureWith(t, publisherFiles(t), keep)
	f.signed("prop-0001")
	if f.delivery.count() != 0 {
		t.Fatal("게시기 액션의 문서를 bot-guard 폴더로 넘김")
	}
	code, first := f.envelope("prop-0001")
	if code != 200 {
		t.Fatalf("%d %s", code, first)
	}
	stored, err := f.store.EnvelopeStore.Envelope(context.Background(), "prop-0001")
	if err != nil || first != string(stored) {
		t.Fatalf("저장한 바이트와 다름: %s %v", first, err)
	}
	verifier, err := f.signer.Verifier()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := verifier.Verify([]byte(first), f.now); err != nil || got.Payload.ProposalID != "prop-0001" {
		t.Fatalf("%+v %v", got, err)
	}
	// 읽는 쪽이 응답을 잃어도 다시 읽는다.
	if code, again := f.envelope("prop-0001"); code != 200 || again != first {
		t.Fatalf("다시 읽음 %d %s", code, again)
	}
	if strings.Contains(f.log.String(), "secret-") || strings.Contains(f.log.String(), "payload") {
		t.Fatalf("로그에 문서가 있음: %s", f.log)
	}
}

func TestEnvelope_RejectsOtherCaller(t *testing.T) {
	f := newFixtureWith(t, publisherFiles(t), keep)
	f.signed("prop-0001")
	code, body := f.serve(f.envelopeRequest(CallerOntology, "prop-0001"))
	want(t, code, body, 403, errBody("wrong_caller"))
	r := f.envelopeRequest(CallerRuntime, "prop-0001")
	r.Header.Del(reqauth.HeaderSignature)
	code, body = f.serve(r)
	want(t, code, body, 401, errBody("unauthorized"))
	// 다른 제안의 요청에 붙인 서명
	r = f.envelopeRequest(CallerRuntime, "prop-0002")
	r.URL.Path, r.RequestURI = "/v1/approvals/prop-0001/envelope", "/v1/approvals/prop-0001/envelope"
	code, body = f.serve(r)
	want(t, code, body, 401, errBody("unauthorized"))
}

// bot-guard가 실행하는 액션의 문서는 폴더로만 나가고 저장소에 남지 않는다.
func TestEnvelope_GuardActionStaysOut(t *testing.T) {
	f := newFixture(t, keep)
	f.signed("prop-0001")
	if f.delivery.count() != 1 {
		t.Fatalf("폴더로 넘긴 문서 %d개", f.delivery.count())
	}
	if _, err := f.store.EnvelopeStore.Envelope(context.Background(), "prop-0001"); !errors.Is(err, approval.ErrNoEnvelope) {
		t.Fatalf("저장소에 문서가 있음: %v", err)
	}
	code, body := f.envelope("prop-0001")
	want(t, code, body, 404, errBody("no_envelope"))
}

// 저장소에 문서가 있어도 정의의 실행기, 제안 ID, 서명을 다시 본다.
func TestEnvelope_ChecksStoredDocumentAgain(t *testing.T) {
	doc := func(f *fixture) []byte {
		t.Helper()
		b, err := f.store.EnvelopeStore.Envelope(context.Background(), "prop-0001")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	t.Run("실행기가 guard로 바뀜", func(t *testing.T) {
		f := newFixtureWith(t, publisherFiles(t), keep)
		f.signed("prop-0001")
		deps := f.deps
		deps.Files = testFiles(t)
		var err error
		if f.handler, err = New(deps); err != nil {
			t.Fatal(err)
		}
		code, body := f.envelope("prop-0001")
		want(t, code, body, 404, errBody("no_envelope"))
	})
	t.Run("다른 제안의 문서", func(t *testing.T) {
		f := newFixtureWith(t, publisherFiles(t), keep)
		f.signed("prop-0001")
		f.put("prop-0002", nil)
		f.signed("prop-0002")
		f.store.envelope = doc(f)
		code, body := f.envelope("prop-0002")
		want(t, code, body, 404, errBody("no_envelope"))
	})
	t.Run("고친 문서", func(t *testing.T) {
		f := newFixtureWith(t, publisherFiles(t), keep)
		f.signed("prop-0001")
		f.store.envelope = []byte(strings.Replace(string(doc(f)), `"sig":"`, `"sig":"A`, 1))
		code, body := f.envelope("prop-0001")
		want(t, code, body, 404, errBody("no_envelope"))
	})
}

func TestEnvelope_NotSigned(t *testing.T) {
	f := newFixtureWith(t, publisherFiles(t), keep)
	code, body := f.envelope("prop-0001")
	want(t, code, body, 404, errBody("unknown_proposal"))
	value := f.cardOf("prop-0001")
	code, body = f.envelope("prop-0001")
	want(t, code, body, 409, errBody("not_signed"))
	f.approve(alice, value)
	code, body = f.envelope("prop-0001")
	want(t, code, body, 409, errBody("not_signed"))
	f.press(bob, "approval.reject", value)
	code, body = f.envelope("prop-0001")
	want(t, code, body, 409, errBody("not_signed"))
}

func TestEnvelope_SignFailure(t *testing.T) {
	for name, fault := range map[string]func(*fixture){
		"서명 실패": func(f *fixture) { f.detailErr, f.detailOK = errors.New("down"), 1 },
		"저장 실패": func(f *fixture) { f.store.finishSigned = errors.New("disk full") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixtureWith(t, publisherFiles(t), keep)
			value := f.cardOf("prop-0001")
			f.approve(alice, value)
			fault(f)
			code, body := f.approve(bob, value)
			want(t, code, body, 200, outcome("failed", "sign_failed", 2, 2))
			code, body = f.envelope("prop-0001")
			want(t, code, body, 409, errBody("not_signed"))
			if s := f.state("prop-0001"); !s.Claimed || !s.DeliveryFailedAt.IsZero() || f.delivery.count() != 0 {
				t.Fatalf("상태 %+v, 폴더로 넘긴 문서 %d개", s, f.delivery.count())
			}
		})
	}
}

func TestEnvelope_Expired(t *testing.T) {
	f := newFixtureWith(t, publisherFiles(t), keep)
	f.signed("prop-0001")
	f.now = t0.Add(time.Hour - time.Second)
	if code, body := f.envelope("prop-0001"); code != 200 {
		t.Fatalf("기한 전 %d %s", code, body)
	}
	f.now = t0.Add(time.Hour)
	code, body := f.envelope("prop-0001")
	want(t, code, body, 410, errBody("expired"))
}

func TestEnvelope_BadRequestAndStoreDown(t *testing.T) {
	f := newFixtureWith(t, publisherFiles(t), keep)
	f.signed("prop-0001")
	code, body := f.envelope("-bad")
	want(t, code, body, 400, errBody("bad_request"))
	f.store.get = errors.New("db")
	code, body = f.envelope("prop-0001")
	want(t, code, body, 503, errBody("store_unavailable"))
	f.store.get, f.store.readEnvelope = nil, errors.New("db")
	code, body = f.envelope("prop-0001")
	want(t, code, body, 503, errBody("store_unavailable"))
}

// 서명을 저장한 뒤 넘기기 전에 프로세스가 죽어도 새 프로세스가 같은 문서를 내준다.
func TestEnvelope_SurvivesRestart(t *testing.T) {
	f := newFixtureWith(t, publisherFiles(t), keep)
	f.signed("prop-0001")
	_, first := f.envelope("prop-0001")
	if err := f.close(); err != nil {
		t.Fatal(err)
	}
	states, err := sqlitestore.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = states.Close() })
	if err := states.PrepareEnvelopes(t.Context()); err != nil {
		t.Fatal(err)
	}
	deps := f.deps
	deps.States, deps.Envelopes = states, states
	if f.handler, err = New(deps); err != nil {
		t.Fatal(err)
	}
	if code, body := f.envelope("prop-0001"); code != 200 || body != first {
		t.Fatalf("다시 뜬 뒤 %d %s", code, body)
	}
}

// 켜지 않으면 경로가 없고 게시기 액션으로는 시작하지 않는다. 시작하면 그 문서가 bot-guard 폴더로 간다.
func TestEnvelope_OffByDefault(t *testing.T) {
	f := newFixture(t)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, f.envelopeRequest(CallerRuntime, "prop-0001"))
	if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") == "application/json" {
		t.Fatalf("끈 경로가 답함: %d %s", w.Code, w.Body)
	}
	deps := f.deps
	deps.Files = publisherFiles(t)
	if _, err := New(deps); err == nil || !strings.Contains(err.Error(), "APPROVAL_ENVELOPE_API") {
		t.Fatalf("끈 채 게시기 액션을 켬: %v", err)
	}
}

func TestDeleteExpiredEnvelopes(t *testing.T) {
	f := newFixtureWith(t, publisherFiles(t), keep)
	f.signed("prop-0001")
	ctx := context.Background()
	left := func(now time.Time) bool {
		t.Helper()
		deleteExpired(ctx, f.store, f.deps.Log, now)
		_, err := f.store.EnvelopeStore.Envelope(ctx, "prop-0001")
		if err != nil && !errors.Is(err, approval.ErrNoEnvelope) {
			t.Fatal(err)
		}
		return err == nil
	}
	expires := f.state("prop-0001").ExpiresAt
	// 복제본의 시계가 앞서도 다른 복제본이 아직 내주는 문서를 지우지 않는다.
	if !left(expires.Add(envelopeGrace)) {
		t.Fatal("여유 안의 문서를 지움")
	}
	if left(expires.Add(envelopeGrace + time.Second)) {
		t.Fatal("기한이 지난 문서가 남음")
	}
	f.store.deleteEnvelopes = errors.New("db down")
	f.log.Reset()
	deleteExpired(ctx, f.store, f.deps.Log, expires)
	if !strings.Contains(f.log.String(), "db down") {
		t.Fatalf("지우지 못한 일이 로그에 없음: %s", f.log)
	}
}

func TestDefinitions_Executor(t *testing.T) {
	for _, value := range []string{`"executor":"runtime"`, `"executor":""`, `"executor":null`, `"owner_team":""`} {
		if _, err := loadDefinitions([]byte(swap(t, actionsJSON, `"executor":"guard"`, value))); err == nil {
			t.Errorf("%s를 받음", value)
		}
	}
	version := func(v, executor string) definition {
		return definition{
			card: signature.ActionDef{Action: "create_issue", Version: v}, executor: executor, submission: Submission{Approvals: 1},
		}
	}
	mixed := []definition{version("a", executorGuard), version("b", executorPublisher)}
	if err := checkRules(map[string]Rule{"create_issue": {MinApprovals: 1}}, mixed); err == nil {
		t.Error("실행기가 다른 버전이 섞인 액션을 켬")
	}
}
