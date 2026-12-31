package service

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/card"
)

// evidenceSource는 사람마다 다르게 보이는 가짜 근거다.
type evidenceSource struct {
	severity map[string]string // 사람 → 지금 값
	err      error
	hang     bool
	asked    []string // <제안> <사람>
}

func (s *evidenceSource) Evidence(ctx context.Context, id, viewer string) ([]card.Evidence, error) {
	s.asked = append(s.asked, id+" "+viewer)
	if s.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.err != nil {
		return nil, s.err
	}
	severity, ok := s.severity[viewer]
	if !ok {
		return []card.Evidence{{State: card.EvidenceUnavailable}}, nil
	}
	return []card.Evidence{{
		State: card.EvidenceChanged, Type: "Alert", ID: "alert:1", ObservedAt: t0, Stale: new(false), Changed: []string{"severity"},
		Now:  map[string]jsontext.Value{"severity": jsontext.Value(`"` + severity + `"`)},
		Then: map[string]jsontext.Value{"severity": jsontext.Value(`"was-low"`)},
	}}, nil
}

func evidenceFixture(t *testing.T) (*fixture, *evidenceSource, string) {
	t.Helper()
	s := &evidenceSource{severity: map[string]string{"person:alice": "alice-sees", "person:bob": "bob-sees"}}
	f := newFixture(t, func(d *Deps) { d.Evidence = s })
	return f, s, f.cardOf("prop-0001")
}

// confirm은 근거를 보인 답을 확인하고 그 글의 승인 버튼 값을 돌려준다.
func confirm(t *testing.T, code int, body, wantCode string, approvals int, mark string) string {
	t.Helper()
	var out struct {
		Outcome   string       `json:"outcome"`
		Code      string       `json:"code"`
		Approvals int          `json:"approvals"`
		Required  int          `json:"required"`
		Message   card.Message `json:"ephemeral_message"`
	}
	if err := json.Unmarshal([]byte(body), &out, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if code != 200 || out.Outcome != "confirm" || out.Code != wantCode || out.Approvals != approvals || out.Required != 2 || !strings.Contains(body, mark) {
		t.Fatalf("%d %s", code, body)
	}
	last := out.Message.Blocks[len(out.Message.Blocks)-1]
	if len(last.Elements) != 1 || last.Elements[0].ActionID != "approval.approve" {
		t.Fatalf("버튼 %+v", last)
	}
	return last.Elements[0].Value
}

func (f *fixture) wantApprovers(want string) {
	f.t.Helper()
	if got := strings.Join(f.state("prop-0001").Approvers, ","); got != want {
		f.t.Fatalf("승인자 %q, 원하는 값 %q", got, want)
	}
}

// 첫 클릭은 근거를 보일 뿐이고, 본 근거의 버튼을 눌러야 승인된다.
func TestEvidence_ShownBeforeApproval(t *testing.T) {
	f, s, value := evidenceFixture(t)
	code, body := f.approve(alice, value)
	seen := confirm(t, code, body, "", 0, `지금: \"alice-sees\"`)
	if !strings.Contains(body, `제안 때: \"was-low\"`) || !strings.Contains(body, "ai-workkit/bot-guard") {
		t.Fatalf("제안 때의 값이나 대상이 없음: %s", body)
	}
	f.wantApprovers("")
	// 카드의 버튼을 다시 눌러도 승인되지 않는다.
	code, body = f.approve(alice, value)
	confirm(t, code, body, "", 0, "alice-sees")
	f.wantApprovers("")

	code, body = f.approve(alice, seen)
	want(t, code, body, 200, outcome("recorded", "", 1, 2))
	f.wantApprovers("person:alice")
	code, body = f.approve(bob, value)
	seen = confirm(t, code, body, "", 1, "bob-sees")
	if strings.Contains(body, "alice-sees") {
		t.Fatalf("다른 사람이 보는 값이 섞임: %s", body)
	}
	code, body = f.approve(bob, seen)
	want(t, code, body, 200, outcome("signed", "", 2, 2))
	if f.delivery.count() != 1 {
		t.Fatalf("문서 %d개", f.delivery.count())
	}
	for _, ask := range s.asked {
		if ask != "prop-0001 person:alice" && ask != "prop-0001 person:bob" {
			t.Errorf("물은 것 %q", ask)
		}
	}
}

// 본 뒤에 근거가 바뀌었거나 다른 사람이 본 버튼이면 승인하지 않고 지금 근거를 다시 보인다.
func TestEvidence_ChangedAfterSeen(t *testing.T) {
	f, s, value := evidenceFixture(t)
	code, body := f.approve(alice, value)
	seen := confirm(t, code, body, "", 0, "alice-sees")

	code, body = f.approve(bob, seen)
	confirm(t, code, body, "evidence_changed", 0, "bob-sees")
	f.wantApprovers("")

	s.severity["person:alice"] = "alice-sees-new"
	code, body = f.approve(alice, seen)
	again := confirm(t, code, body, "evidence_changed", 0, "alice-sees-new")
	f.wantApprovers("")
	code, body = f.approve(alice, seen)
	confirm(t, code, body, "evidence_changed", 0, "alice-sees-new")
	code, body = f.approve(alice, again)
	want(t, code, body, 200, outcome("recorded", "", 1, 2))
}

// 볼 수 없는 근거도 지우지 않고 알린다.
func TestEvidence_UnavailableIsShown(t *testing.T) {
	f, _, value := evidenceFixture(t)
	f.roles.holders["member@team:devex"] = append(f.roles.holders["member@team:devex"], "person:dave")
	code, body := f.approve(dave, value)
	seen := confirm(t, code, body, "", 0, "근거 1: 없거나 볼 수 없음")
	code, body = f.approve(dave, seen)
	want(t, code, body, 200, outcome("recorded", "", 1, 2))
}

// 근거를 읽지 못하면 첫 클릭도, 근거를 본 뒤의 클릭도 승인하지 않는다.
func TestEvidence_UnreadableIsNotApproved(t *testing.T) {
	f, s, value := evidenceFixture(t)
	code, body := f.approve(alice, value)
	seen := confirm(t, code, body, "", 0, "alice-sees")
	s.err = errors.New("온톨로지 멈춤")
	for _, v := range []string{value, seen} {
		code, body = f.approve(alice, v)
		want(t, code, body, 503, errBody("evidence_unavailable"))
	}
	f.wantApprovers("")
	if !strings.Contains(f.log.String(), "온톨로지 멈춤") {
		t.Fatal("원인이 로그에 없음")
	}
	s.err = nil
	code, body = f.approve(alice, seen)
	want(t, code, body, 200, outcome("recorded", "", 1, 2))
}

// 관문은 2초까지 기다린다. 온톨로지가 답하지 않아도 그 안에 답한다.
func TestEvidence_AnswersWithinGatewayDeadline(t *testing.T) {
	f, s, value := evidenceFixture(t)
	code, body := f.approve(alice, value)
	seen := confirm(t, code, body, "", 0, "alice-sees")
	s.hang = true
	for _, v := range []string{value, seen} {
		start := time.Now()
		code, body = f.approve(alice, v)
		if took := time.Since(start); took > 1900*time.Millisecond {
			t.Errorf("%s 걸림", took)
		}
		want(t, code, body, 503, errBody("evidence_unavailable"))
	}
	s.hang = false
	// 역할 확인이 멈춰도 근거를 보이는 클릭은 기한 안에 끝난다.
	slow := roleFunc(func(ctx context.Context, _ string, _ []string, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	f = newFixture(t, func(d *Deps) { d.Evidence, d.Roles = s, slow })
	value = f.cardOf("prop-0001")
	start := time.Now()
	code, body = f.approve(alice, value)
	if took := time.Since(start); took > 1900*time.Millisecond {
		t.Errorf("%s 걸림", took)
	}
	want(t, code, body, 503, errBody("role_unavailable"))
	f.wantApprovers("")
}

// 근거를 볼 사람은 payload의 user.id로만 정한다. 다른 자리에 적힌 사람은 쓰지 않는다.
func TestEvidence_ViewerIsTheClicker(t *testing.T) {
	f, s, value := evidenceFixture(t)
	body := swap(t, click(t, alice, "approval.approve", value), `{"type":"block_actions",`,
		`{"viewer":"person:bob","user_id":"U0002","type":"block_actions",`)
	body = swap(t, body, `"username":"user"`, `"username":"U0002","name":"person:bob"`)
	body = swap(t, body, `"blocks":[]`, `"user":"U0002","blocks":[]`)
	body = swap(t, body, `"type":"button","action_id"`, `"type":"button","user":"U0002","action_id"`)
	code, got := f.serve(f.request(CallerRuntime, "/v1/interactions?viewer=person:bob", body))
	confirm(t, code, got, "", 0, "alice-sees")
	if len(s.asked) != 1 || s.asked[0] != "prop-0001 person:alice" {
		t.Fatalf("물은 것 %q", s.asked)
	}
}

// 승인할 수 없는 클릭에는 근거를 내주지 않고 전과 같은 이유로 답한다. 근거를 본 것처럼 꾸민 버튼 값도 같다.
func TestEvidence_RefusedClickSeesNothing(t *testing.T) {
	f, s, value := evidenceFixture(t)
	forged := card.ConfirmValue(strings.Repeat("0", 64), value)
	for user, code := range map[string]string{carol: "self_approval", dave: "not_allowed"} {
		status, body := f.approve(user, value)
		want(t, status, body, 200, outcome("refused", code, 0, 2))
		if len(s.asked) != 0 {
			t.Fatalf("근거를 읽음: %q", s.asked)
		}
		status, body = f.approve(user, forged)
		want(t, status, body, 200, outcome("refused", code, 0, 2))
		s.asked = nil
	}
	status, body := f.approve(alice, strings.Repeat("0", 64)+":prop-0001")
	want(t, status, body, 200, outcome("refused", "card_mismatch", 0, 2))
	status, body = f.approve(alice, value)
	status, body = f.approve(alice, confirm(t, status, body, "", 0, "alice-sees"))
	want(t, status, body, 200, outcome("recorded", "", 1, 2))
	status, body = f.approve(alice, value)
	want(t, status, body, 200, outcome("refused", "duplicate_click", 1, 2))
	f.now = f.now.Add(2 * time.Hour)
	status, body = f.approve(bob, value)
	want(t, status, body, 200, outcome("refused", "expired", 1, 2))
}

// 거절은 실행을 막기만 하므로 근거를 기다리지 않는다.
func TestEvidence_RejectDoesNotWait(t *testing.T) {
	f, s, value := evidenceFixture(t)
	s.err = errors.New("온톨로지 멈춤")
	code, body := f.press(alice, "approval.reject", value)
	want(t, code, body, 200, outcome("rejected", "", 0, 0))
	if len(s.asked) != 0 {
		t.Fatalf("근거를 읽음: %q", s.asked)
	}
}

// 근거의 값은 누른 사람에게 답할 때만 나간다. 방에 올리는 카드와 로그에는 없다.
func TestEvidence_ValuesStayInTheAnswer(t *testing.T) {
	f, _, value := evidenceFixture(t)
	code, body := f.approve(alice, value)
	seen := confirm(t, code, body, "", 0, "alice-sees")
	f.approve(alice, seen)
	_, message := f.propose("prop-0001")
	for name, text := range map[string]string{"로그": f.log.String(), "카드": message} {
		if strings.Contains(text, "alice-sees") || strings.Contains(text, "was-low") {
			t.Errorf("%s에 근거의 값이 있음: %s", name, text)
		}
	}
	if !strings.Contains(f.log.String(), `"outcome":"confirm"`) {
		t.Error("근거를 보인 클릭이 로그에 없음")
	}
}

// 끄면 첫 클릭에 승인하던 그대로다. 켠 동안 보낸 버튼도 승인으로 받는다.
func TestEvidence_OffKeepsFirstClick(t *testing.T) {
	f := newFixture(t)
	value := f.cardOf("prop-0001")
	code, body := f.approve(alice, value)
	want(t, code, body, 200, `{"outcome":"recorded","code":"","approvals":1,"required":2}`)
	code, body = f.approve(bob, card.ConfirmValue(strings.Repeat("0", 64), value))
	want(t, code, body, 200, outcome("signed", "", 2, 2))
}
