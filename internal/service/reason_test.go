package service

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/card"
	"github.com/ai-workkit/bot-approval/signature"
)

func withReasons(d *Deps) { d.Reasons = true }

// setReasons는 같은 DB로 설정만 바꿔 다시 시작한 게이트다.
func (f *fixture) setReasons(on bool) {
	f.t.Helper()
	f.deps.Reasons = on
	h, err := New(f.deps)
	if err != nil {
		f.t.Fatal(err)
	}
	f.handler = h
}

// rejectFor는 카드의 메뉴에서 value를 고른 클릭이다.
func (f *fixture) rejectFor(user, value string) (int, string) {
	f.t.Helper()
	body := swap(f.t, click(f.t, user, "approval.reject", "__VALUE__"),
		`"type":"button"`, `"type":"static_select"`)
	body = swap(f.t, body, `"value":"__VALUE__"`, `"selected_option":{"text":{"type":"plain_text","text":"x"},"value":"`+value+`"}`)
	return f.serve(f.request(CallerRuntime, "/v1/interactions", body))
}

// shown은 접수 응답의 카드에서 승인 버튼의 값과 거절하는 요소를 꺼낸다.
func (f *fixture) shown(id string, wantCode int) (string, card.Element) {
	f.t.Helper()
	code, body := f.propose(id)
	var out struct {
		Message card.Message `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || code != wantCode {
		f.t.Fatalf("접수 %d %s %v", code, body, err)
	}
	actions := out.Message.Blocks[len(out.Message.Blocks)-1].Elements
	return actions[0].Value, actions[1]
}

func (f *fixture) signedTemplate() int64 {
	f.t.Helper()
	v, err := f.signer.Verifier()
	if err != nil {
		f.t.Fatal(err)
	}
	if f.delivery.count() != 1 {
		f.t.Fatalf("승인 문서 %d개", f.delivery.count())
	}
	doc, err := v.Verify(f.delivery.docs[0], f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	return doc.Payload.CardTemplate
}

func TestReasons_RejectKeepsChosenCode(t *testing.T) {
	api := &recorder{}
	f := newFixture(t, withReasons)
	_, menu := f.shown("prop-0001", http.StatusCreated)
	if menu.Type != "static_select" || len(menu.Options) != 6 {
		t.Fatalf("메뉴가 아님: %+v", menu)
	}
	value := menu.Options[1].Value

	code, body := f.rejectFor(carol, value) // 요청한 사람도 거절할 수 있다
	want(t, code, body, 200, outcome("rejected", "", 0, 0))
	code, body = f.rejectFor(alice, menu.Options[5].Value)
	want(t, code, body, 200, outcome("rejected", "", 0, 0))
	f.sender(api).sendAll(t.Context())
	wanted := []approval.Decision{{Kind: approval.EventRejected, Actor: "person:carol", Role: "member", Refusal: "weak_evidence", At: t0}}
	if got := api.recorded["prop-0001"]; !slices.Equal(got, wanted) {
		t.Fatalf("기록 %+v", got)
	}
}

// 권한과 형식 검사는 버튼과 같다. 거부한 클릭은 상태를 바꾸지 않는다.
func TestReasons_RefusedClicks(t *testing.T) {
	f := newFixture(t, withReasons)
	button, _ := f.shown("prop-0001", http.StatusCreated)
	for _, tc := range []struct {
		name, user, value string
		code              int
		body              string
	}{
		{"모르는 코드", alice, "because:" + button, 400, errBody("bad_request")},
		{"코드 없음", alice, button, 400, errBody("bad_request")},
		{"카드 해시 없음", alice, "other:prop-0001", 400, errBody("bad_request")},
		{"접수하지 않은 제안", alice, "other:" + strings.Repeat("0", 64) + ":prop-9999", 404, errBody("unknown_proposal")},
		{"역할 없음", dave, "other:" + button, 200, outcome("refused", "not_allowed", 0, 0)},
	} {
		code, body := f.rejectFor(tc.user, tc.value)
		if code != tc.code || body != tc.body {
			t.Errorf("%s: %d %s", tc.name, code, body)
		}
	}
	if s := f.state("prop-0001"); s.Rejected || s.RejectedReason != "" {
		t.Fatalf("상태 %+v", s)
	}
}

// 이미 올라간 카드는 설정을 바꾼 뒤에도 그대로 승인하고 거절하며, 다시 접수하면 같은 카드가 나온다.
func TestReasons_ShownCardsSurviveSwitch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		before   bool
		element  string
		template int64
	}{
		{"끈 채로 올린 카드를 켠 뒤에", false, "button", signature.CardTemplate},
		{"켠 채로 올린 카드를 끈 뒤에", true, "static_select", signature.CardTemplateReasons},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(d *Deps) { d.Reasons = tc.before })
			f.put("prop-0002", nil)
			value, reject := f.shown("prop-0001", http.StatusCreated)
			other, _ := f.shown("prop-0002", http.StatusCreated)
			if reject.Type != tc.element {
				t.Fatalf("거절하는 자리 %+v", reject)
			}
			f.approve(alice, value)
			f.setReasons(!tc.before)

			again, rejectAgain := f.shown("prop-0001", http.StatusOK)
			if again != value || rejectAgain.Type != tc.element {
				t.Fatalf("다시 접수한 카드가 다름: %s %+v", again, rejectAgain)
			}
			code, body := f.approve(bob, value)
			want(t, code, body, 200, outcome("signed", "", 2, 2))
			if got := f.signedTemplate(); got != tc.template {
				t.Fatalf("card_template %d", got)
			}

			reason := ""
			if tc.before {
				reason = "not_needed"
				code, body = f.rejectFor(bob, reason+":"+other)
			} else {
				code, body = f.press(bob, "approval.reject", other)
			}
			want(t, code, body, 200, outcome("rejected", "", 0, 0))
			if s := f.state("prop-0002"); !s.Rejected || s.RejectedReason != reason {
				t.Fatalf("상태 %+v", s)
			}
		})
	}
}

// 켠 뒤에도 바뀐 내용은 어느 템플릿과도 맞지 않는다.
func TestReasons_ChangedCardStillConflicts(t *testing.T) {
	f := newFixture(t, withReasons)
	value, _ := f.shown("prop-0001", http.StatusCreated)
	f.params = signature.Params{signature.StringParam("title", "other")}
	code, body := f.propose("prop-0001")
	want(t, code, body, 409, errBody("proposal_conflict"))
	code, body = f.approve(alice, value)
	want(t, code, body, 409, errBody("proposal_changed"))
}

// 메뉴에 담을 수 없는 긴 ID도 접수하고 버튼으로 거절한다.
func TestReasons_LongIDKeepsButton(t *testing.T) {
	f := newFixture(t, withReasons)
	for n, element := range map[int]string{card.MaxReasonProposalID: "static_select", card.MaxReasonProposalID + 1: "button"} {
		id := strings.Repeat("a", n)
		f.put(id, nil)
		value, reject := f.shown(id, http.StatusCreated)
		if reject.Type != element {
			t.Fatalf("%d자: %s", n, reject.Type)
		}
		if element == "button" {
			code, body := f.press(alice, "approval.reject", value)
			want(t, code, body, 200, outcome("rejected", "", 0, 0))
		}
	}
}

// 이유를 모르는 판의 온톨로지가 거부하면 이유만 빼고 거절은 보낸다.
func TestReasons_OldOntologyStillGetsRejection(t *testing.T) {
	sent := []string{}
	api := &recorder{}
	api.set(func(_ string, d approval.Decision) error {
		sent = append(sent, d.Refusal)
		if d.Refusal != "" {
			return &DecisionRefusedError{Code: "bad_request"}
		}
		return nil
	})
	f := newFixture(t, withReasons)
	_, menu := f.shown("prop-0001", http.StatusCreated)
	f.rejectFor(alice, menu.Options[0].Value)
	s := f.sender(api)
	s.sendAll(t.Context())
	s.sendAll(t.Context())
	wanted := approval.Decision{Kind: approval.EventRejected, Actor: "person:alice", Role: "member", At: t0}
	if got := api.recorded["prop-0001"]; !slices.Equal(sent, []string{"wrong_target", ""}) || len(got) != 1 || got[0] != wanted {
		t.Fatalf("보낸 이유 %q, 기록 %+v", sent, got)
	}
	if s := f.state("prop-0001"); s.RejectedReason != "wrong_target" || len(f.left()) != 0 {
		t.Fatalf("상태 %+v, 남은 제안 %v", s, f.left())
	}
}

// 이유와 상관없는 거부나 응답 없음에는 이유를 빼지 않는다.
func TestReasons_OtherFailuresKeepReason(t *testing.T) {
	for name, answer := range map[string]error{"이미 닫힌 제안": &DecisionRefusedError{Code: "proposal_closed"}, "멈춤": errDown} {
		t.Run(name, func(t *testing.T) {
			api := &recorder{answer: func(_ string, d approval.Decision) error {
				if d.Refusal == "" {
					t.Error("이유를 빼고 보냄")
				}
				return answer
			}}
			f := newFixture(t, withReasons)
			_, menu := f.shown("prop-0001", http.StatusCreated)
			f.rejectFor(alice, menu.Options[0].Value)
			f.sender(api).sendAll(context.Background())
			if calls := api.take(); len(calls) != 1 {
				t.Fatalf("보낸 것 %v", calls)
			}
		})
	}
}

// 사람이 누르지 않는 정책 승인은 켜도 템플릿 1이다.
func TestReasons_PolicyKeepsTemplate(t *testing.T) {
	f, _ := policyFixture(t)
	f.setReasons(true)
	if code, body := f.propose("prop-0001"); code != 201 {
		t.Fatalf("접수 %d %s", code, body)
	}
	code, document := f.envelope("prop-0001")
	v, err := f.signer.Verifier()
	if err != nil || code != 200 {
		t.Fatalf("문서 %d %s %v", code, document, err)
	}
	if doc, err := v.Verify([]byte(document), f.now.Add(time.Second)); err != nil || doc.Payload.CardTemplate != signature.CardTemplate {
		t.Fatalf("%+v %v", doc, err)
	}
}
