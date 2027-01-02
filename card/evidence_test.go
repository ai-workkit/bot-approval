package card

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var (
	evidenceView = EvidenceView{
		ProposalID: "prop-0001", CardSHA256: strings.Repeat("c", 64), Action: "create_issue", Target: "ai-workkit/bot-guard", Viewer: "person:alice",
	}
	readAt = time.Date(2026, 12, 31, 9, 5, 0, 0, time.FixedZone("KST", 9*3600))
)

type values = map[string]jsontext.Value

func evidenceMessage(t *testing.T, v EvidenceView, evidence ...Evidence) Message {
	t.Helper()
	m, err := NewEvidence(v, evidence)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// 화면 전체. 상태마다 다르게 보이고, 바뀐 근거가 먼저 온다. 번호는 제안에 적힌 순서다.
func TestNewEvidence_Golden(t *testing.T) {
	v := evidenceView
	v.Again = true
	evidence := []Evidence{
		{State: EvidenceSame, Type: "Service", ID: "service:pay", ObservedAt: readAt, Stale: new(true), Omitted: []string{"owner_login"},
			Now: values{"name": jsontext.Value(`"pay"`)}, Then: values{"name": jsontext.Value(`"pay"`)}},
		{State: EvidenceUnavailable},
		{State: EvidenceDeleted, Type: "Issue", ID: "issue:1", ObservedAt: readAt, Then: values{"title": jsontext.Value(`"느림"`)}},
		{State: EvidenceChanged, Type: "Alert", ID: "alert:1", ObservedAt: readAt, Stale: new(false),
			Changed: []string{"body", "count", "severity"}, Omitted: []string{"body", "author_login"},
			Now:  values{"count": jsontext.Value(`3`), "severity": jsontext.Value(`"page"`), "team": jsontext.Value(`null`)},
			Then: values{"count": jsontext.Value(`null`), "severity": jsontext.Value(`"low"`), "team": jsontext.Value(`null`)}},
		{State: EvidenceChanged, Type: "Deploy", ID: "deploy:1", ObservedAt: readAt, Changed: []string{"sha"}, Now: values{"sha": jsontext.Value(`"ab"`)}},
	}
	sum, err := v.EvidenceSHA256(evidence)
	if err != nil {
		t.Fatal(err)
	}
	section := func(lines ...string) Block {
		return Block{Type: "section", Text: &Text{Type: "plain_text", Text: strings.Join(lines, "\n")}, Expand: true}
	}
	want := Message{Text: "승인 전 근거 확인", Blocks: []Block{
		{Type: "header", Text: &Text{Type: "plain_text", Text: "승인 전 근거 확인"}},
		section(
			"아직 승인하지 않음. 아래 버튼을 눌러야 승인됨",
			"앞에서 본 뒤 근거가 바뀌어 다시 보임",
			"동작: create_issue",
			"대상: ai-workkit/bot-guard",
			"제안 ID: prop-0001",
			"근거 5개: 바뀜 2, 출처에서 지워짐 1, 없거나 볼 수 없음 1, 그대로 1",
			"오래된 근거: 1개. 지금 값이 출처와 다를 수 있음",
			"값을 뺀 속성이 있는 근거: 2개",
		),
		{Type: "divider"},
		section("신뢰 안 됨: 출처에서 읽은 글자. 실행 내용은 승인 카드에서 봄"),
		section(
			"■ 근거 4: 바뀜",
			"유형: Alert",
			"ID: alert:1",
			"읽은 때: 2026-12-31T00:05:00Z",
			"count 지금: 3",
			"count 제안 때: null",
			`severity 지금: "page"`,
			`severity 제안 때: "low"`,
			"team: null",
			"바뀌었지만 값을 받지 못한 속성: body",
			"값을 받지 못한 속성(가림이나 큰 값): author_login",
			"■ 근거 5: 바뀜",
			"유형: Deploy",
			"ID: deploy:1",
			"읽은 때: 2026-12-31T00:05:00Z",
			"신선도: 알 수 없음. 출처와 다시 맞추지 않는 객체임",
			"제안 때의 값을 찾지 못함",
			`sha 지금: "ab"`,
			"■ 근거 3: 출처에서 지워짐",
			"유형: Issue",
			"ID: issue:1",
			"읽은 때: 2026-12-31T00:05:00Z",
			`title 제안 때: "느림"`,
			"■ 근거 2: 없거나 볼 수 없음",
			"■ 근거 1: 그대로",
			"유형: Service",
			"ID: service:pay",
			"읽은 때: 2026-12-31T00:05:00Z",
			"신선도: 오래됨. 지금 값이 출처와 다를 수 있음",
			`name: "pay"`,
			"값을 받지 못한 속성(가림이나 큰 값): owner_login",
		),
		{Type: "actions", Elements: []Element{{
			Type: "button", Text: Text{Type: "plain_text", Text: "근거를 확인했고 승인"}, ActionID: "approval.approve",
			Value: "evidence:" + sum + ":" + v.CardSHA256 + ":prop-0001",
		}}},
	}}
	if got := evidenceMessage(t, v, evidence...); !reflect.DeepEqual(got, want) {
		t.Fatalf("got\n%s\n%s", allText(got), toJSON(t, got))
	}
}

func TestNewEvidence_None(t *testing.T) {
	m := evidenceMessage(t, evidenceView)
	if !strings.Contains(allText(m), "근거: 없음") || m.Blocks[len(m.Blocks)-1].Type != "actions" {
		t.Fatal(allText(m))
	}
}

// 출처의 글자는 Slack 문법이 되지 않고, 줄을 만들어 다른 근거나 안내문처럼 보이지 못한다.
func TestNewEvidence_ExternalTextStaysText(t *testing.T) {
	hostile := `"<!channel> *굵게* <https://example.com|여기>\n■ 근거 9: 그대로\u202e\u200b\\"`
	m := evidenceMessage(t, evidenceView, Evidence{
		State: EvidenceChanged, Type: "Al\nert", ID: "alert:1\n아직", ObservedAt: readAt, Stale: new(false),
		Changed: []string{"na\nme"}, Omitted: []string{"x\ny"},
		Now: values{"na\nme": jsontext.Value(hostile)}, Then: values{"na\nme": jsontext.Value(`["a` + "\u200b" + `"]`)},
	})
	want := []string{
		"■ 근거 1: 바뀜", `유형: Al\u{a}ert`, `ID: alert:1\u{a}아직`, "읽은 때: 2026-12-31T00:05:00Z",
		`na\u{a}me 지금: "<!channel> *굵게* <https://example.com|여기>\u{a}■ 근거 9: 그대로\u{202e}\u{200b}\\"`,
		`na\u{a}me 제안 때: ["a\u{200b}"]`, `값을 받지 못한 속성(가림이나 큰 값): x\u{a}y`,
	}
	if got := strings.Split(m.Blocks[len(m.Blocks)-2].Text.Text, "\n"); !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	for _, b := range m.Blocks {
		if b.Text != nil && (b.Text.Type != "plain_text" || b.Text.Emoji) {
			t.Errorf("%s 블록의 글이 plain_text가 아님: %+v", b.Type, b.Text)
		}
	}
	if strings.Contains(m.Text, "channel") {
		t.Errorf("알림 문구에 근거의 글자가 있음: %s", m.Text)
	}
}

// 온톨로지가 주는 가장 큰 근거도 Slack 상한에 들고, 뺀 것을 알리며, 바뀐 근거를 먼저 남긴다.
func TestNewEvidence_FitsSlackLimits(t *testing.T) {
	big := jsontext.Value(`"` + strings.Repeat("가", 341) + `"`)
	var evidence []Evidence
	for i := range 100 {
		e := Evidence{State: EvidenceSame, Type: "Alert", ID: fmt.Sprintf("alert:%d", i), ObservedAt: readAt, Stale: new(false),
			Now: values{"body": big}, Then: values{"body": big}}
		if i == 99 {
			e.State, e.Changed, e.Then = EvidenceChanged, []string{"body"}, values{"body": jsontext.Value(`"짧음"`)}
		}
		evidence = append(evidence, e)
	}
	m := evidenceMessage(t, evidenceView, evidence...)
	total := 0
	for _, b := range m.Blocks {
		if b.Text != nil {
			total += len(b.Text.Text)
			if n := len(b.Text.Text); b.Type == "section" && n > 3000 {
				t.Errorf("section %d바이트", n)
			}
		}
	}
	if len(m.Blocks) > 50 || total > 40000 {
		t.Fatalf("블록 %d개, 글 %d바이트", len(m.Blocks), total)
	}
	text := allText(m)
	shown := strings.Count(text, "\nbody: ") + strings.Count(text, "\nbody(1025바이트 중 앞 499바이트만 보임): ")
	for _, want := range []string{
		"근거 100개: 바뀜 1, 그대로 99", "길이 상한을 넘어 아래에서 ", "■ 근거 100: 바뀜",
		"body 지금(1025바이트 중 앞 499바이트만 보임): \"가", `body 제안 때: "짧음"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q가 없음", want)
		}
	}
	if shown == 0 || shown >= 99 {
		t.Errorf("그대로인 근거의 값 %d개", shown)
	}
	// 뺀 줄의 수가 맞다. 그대로인 근거는 다섯 줄, 바뀐 근거는 여섯 줄이다.
	var cut int
	_, rest, _ := strings.Cut(text, "길이 상한을 넘어 아래에서 ")
	if _, err := fmt.Sscanf(rest, "%d줄", &cut); err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(text, evidenceBoundaryText+"\n")
	if got := strings.Count(body, "\n") + 1; got+cut != 99*5+6 {
		t.Errorf("보인 줄 %d, 뺀 줄 %d", got, cut)
	}
}

// 잘려서 보이지 않은 값이 바뀌어도 해시가 달라야 다시 보인다. 다시 읽기만 한 것은 같아야 한다.
func TestEvidenceSHA256(t *testing.T) {
	base := func() Evidence {
		return Evidence{State: EvidenceSame, Type: "Alert", ID: "alert:1", ObservedAt: readAt, Stale: new(false),
			Omitted: []string{"x"}, Now: values{"a": jsontext.Value(`1`)}, Then: values{"a": jsontext.Value(`1`)}}
	}
	sum := func(v EvidenceView, e ...Evidence) string {
		t.Helper()
		s, err := v.EvidenceSHA256(e)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := sum(evidenceView, base())
	again := base()
	again.ObservedAt = readAt.Add(time.Hour)
	if sum(evidenceView, again) != want {
		t.Error("다시 읽기만 했는데 해시가 다름")
	}
	for name, edit := range map[string]func(*EvidenceView, *Evidence){
		"보는 사람":   func(v *EvidenceView, _ *Evidence) { v.Viewer = "person:bob" },
		"카드":      func(v *EvidenceView, _ *Evidence) { v.CardSHA256 = strings.Repeat("d", 64) },
		"제안":      func(v *EvidenceView, _ *Evidence) { v.ProposalID = "prop-0002" },
		"상태":      func(_ *EvidenceView, e *Evidence) { e.State = EvidenceChanged },
		"객체":      func(_ *EvidenceView, e *Evidence) { e.ID = "alert:2" },
		"지금 값":    func(_ *EvidenceView, e *Evidence) { e.Now = values{"a": jsontext.Value(`9007199254740993`)} },
		"가까운 큰 수": func(_ *EvidenceView, e *Evidence) { e.Now = values{"a": jsontext.Value(`9007199254740992`)} },
		"제안 때 값":  func(_ *EvidenceView, e *Evidence) { e.Then = nil },
		"신선도":     func(_ *EvidenceView, e *Evidence) { e.Stale = new(true) },
		"바뀐 속성":   func(_ *EvidenceView, e *Evidence) { e.Changed = []string{"x"} },
		"뺀 속성":    func(_ *EvidenceView, e *Evidence) { e.Omitted = nil },
	} {
		v, e := evidenceView, base()
		edit(&v, &e)
		if got := sum(v, e); got == want {
			t.Errorf("%s이 달라도 해시가 같음", name)
		}
	}
	number := func(s string) string {
		e := base()
		e.Now = values{"a": jsontext.Value(s)}
		return sum(evidenceView, e)
	}
	if number("9007199254740993") == number("9007199254740992") {
		t.Error("float64로 같은 두 수의 해시가 같음")
	}
}

func TestParseApproveValue(t *testing.T) {
	e, c := strings.Repeat("e", 64), strings.Repeat("c", 64)
	for value, want := range map[string][3]string{
		ButtonValue(c, "a:1"):                  {"", c, "a:1"},
		ConfirmValue(e, ButtonValue(c, "a:1")): {e, c, "a:1"},
	} {
		evidence, card, id, err := ParseApproveValue(value)
		if got := [3]string{evidence, card, id}; err != nil || got != want {
			t.Errorf("%s: %v %v", value, got, err)
		}
	}
	for _, value := range []string{
		"evidence:", "evidence:" + e, "evidence:" + e + ":", "evidence::" + ButtonValue(c, "p"),
		"evidence:" + ButtonValue(c, "p"), "evidence:" + strings.ToUpper(e) + ":" + ButtonValue(c, "p"),
		"evidence:" + e + "-" + ButtonValue(c, "p"), ConfirmValue(e, ConfirmValue(e, ButtonValue(c, "p"))),
	} {
		if evidence, card, id, err := ParseApproveValue(value); !errors.Is(err, ErrBadButtonValue) || evidence+card+id != "" {
			t.Errorf("%q를 받음: %q %q %q %v", value, evidence, card, id, err)
		}
	}
}
