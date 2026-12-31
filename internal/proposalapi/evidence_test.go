package proposalapi

import (
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/card"
	"github.com/ai-workkit/bot-approval/reqauth"
)

// 온톨로지 docs/design/proposals.md 「승인자가 보는 근거」의 예에 나머지 두 상태를 더한 것이다.
const evidenceJSON = `[` +
	`{"state":"changed","type":"Alert","id":"alert:1","observed_at":"2026-12-31T00:05:00Z","stale":false,"changed":["severity"],"omitted":[],"now":{"severity":"page"},"then":{"severity":"low"}},` +
	`{"state":"unavailable","stale":null,"changed":[],"omitted":[]},` +
	`{"state":"deleted","type":"Issue","id":"issue:1","observed_at":"2026-12-31T00:05:00Z","stale":null,"changed":[],"omitted":["author_login"],"then":{"title":null}},` +
	`{"state":"same","type":"Service","id":"service:1","observed_at":"2026-12-31T00:05:00Z","stale":true,"changed":[],"omitted":[],"now":{"n":1},"then":{"n":1}}]`

func withEvidence(evidence string) string {
	return strings.TrimSuffix(good, "}") + `,"evidence":` + evidence + `}`
}

func TestEvidence_SignsAndReads(t *testing.T) {
	var caller, line string
	var verifyErr error
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		line = r.Method + " " + r.RequestURI
		caller, verifyErr = reqauth.Verify(map[string][]reqauth.Key{Caller: {testKey(t)}}, r, nil, time.Now())
		_, _ = w.Write([]byte(withEvidence(evidenceJSON)))
	})
	got, err := c.Evidence(ctx, "prop-0001", "person:a&viewer=person:b")
	if err != nil {
		t.Fatal(err)
	}
	if verifyErr != nil || caller != "approval" || line != "GET /v1/proposals/prop-0001?viewer=person%3Aa%26viewer%3Dperson%3Ab" {
		t.Fatalf("요청: %q %q %v", line, caller, verifyErr)
	}
	at := time.Date(2026, 12, 31, 0, 5, 0, 0, time.UTC)
	type values = map[string]jsontext.Value
	want := []card.Evidence{
		{State: card.EvidenceChanged, Type: "Alert", ID: "alert:1", ObservedAt: at, Stale: new(false), Changed: []string{"severity"}, Omitted: []string{},
			Now: values{"severity": jsontext.Value(`"page"`)}, Then: values{"severity": jsontext.Value(`"low"`)}},
		{State: card.EvidenceUnavailable},
		{State: card.EvidenceDeleted, Type: "Issue", ID: "issue:1", ObservedAt: at, Changed: []string{}, Omitted: []string{"author_login"},
			Then: values{"title": jsontext.Value(`null`)}},
		{State: card.EvidenceSame, Type: "Service", ID: "service:1", ObservedAt: at, Stale: new(true), Changed: []string{}, Omitted: []string{},
			Now: values{"n": jsontext.Value(`1`)}, Then: values{"n": jsontext.Value(`1`)}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestEvidence_None(t *testing.T) {
	got, err := client(t, respond(200, withEvidence(`[]`))).Evidence(ctx, "prop-0001", "person:a")
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

// 볼 수 없는 근거에 값이 딸려 와도 버린다.
func TestEvidence_UnavailableCarriesNothing(t *testing.T) {
	body := withEvidence(`[{"state":"unavailable","type":"Alert","id":"alert:1","stale":true,"changed":["a"],"omitted":["b"],"now":{"a":1},"then":{"a":2}}]`)
	got, err := client(t, respond(200, body)).Evidence(ctx, "prop-0001", "person:a")
	if want := []card.Evidence{{State: card.EvidenceUnavailable}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
}

// 근거를 담지 않은 답을 근거가 없는 것으로 읽지 않는다. 오류에는 온 값을 넣지 않는다.
func TestEvidence_Refuses(t *testing.T) {
	const same = `{"state":"same","type":"Service","id":"service:1","observed_at":"2026-12-31T00:05:00Z","stale":true,"changed":[],"omitted":[],"now":{"n":"mark-5d1e"},"then":{"n":"mark-5d1e"}}`
	if _, err := client(t, respond(200, withEvidence(`[`+same+`]`))).Evidence(ctx, "prop-0001", "person:a"); err != nil {
		t.Fatal(err)
	}
	edit := func(old, new string) string {
		if !strings.Contains(same, old) {
			t.Fatalf("바꿀 값이 없음: %s", old)
		}
		return withEvidence(`[` + strings.Replace(same, old, new, 1) + `]`)
	}
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"viewer를 모르는 온톨로지": {200, good},
		"evidence가 null":   {200, withEvidence("null")},
		"다른 제안":            {200, strings.Replace(withEvidence(`[]`), "prop-0001", "prop-0002", 1)},
		"읽지 못함":            {503, `{"code":"proposal_unavailable"}`},
		"형식 거부":            {400, `{"code":"bad_request"}`},
		"리다이렉트":            {307, withEvidence(`[]`)},
		"모르는 상태":           {200, edit(`"state":"same"`, `"state":"fresh"`)},
		"상태 없음":            {200, edit(`"state":"same",`, ``)},
		"유형 없음":            {200, edit(`"type":"Service",`, ``)},
		"ID 없음":            {200, edit(`"id":"service:1",`, ``)},
		"읽은 때 없음":          {200, edit(`"observed_at":"2026-12-31T00:05:00Z",`, ``)},
		"stale 없음":         {200, edit(`"stale":true,`, ``)},
		"stale이 글자":        {200, edit(`"stale":true`, `"stale":"true"`)},
		"changed 없음":       {200, edit(`"changed":[],`, ``)},
		"omitted 없음":       {200, edit(`"omitted":[],`, ``)},
		"그대로인데 지금 값이 없음":   {200, edit(`"now":{"n":"mark-5d1e"},`, ``)},
		"그대로인데 바뀐 속성이 있음":  {200, edit(`"changed":[]`, `"changed":["n"]`)},
		"바뀌었는데 바뀐 속성이 없음":  {200, edit(`"state":"same"`, `"state":"changed"`)},
		"지워졌는데 지금 값이 있음":   {200, edit(`"state":"same"`, `"state":"deleted"`)},
		"값이 객체가 아님":        {200, edit(`"now":{"n":"mark-5d1e"}`, `"now":"mark-5d1e"`)},
		"중복 키":             {200, edit(`"now":{"n":"mark-5d1e"}`, `"now":{"n":1,"n":"mark-5d1e"}`)},
		"잘린 JSON":          {200, strings.TrimSuffix(withEvidence(`[`+same+`]`), "}")},
		"상한 초과":            {200, withEvidence(`[]`) + strings.Repeat(" ", maxBodyBytes)},
	} {
		got, err := client(t, respond(tc.status, tc.body)).Evidence(ctx, "prop-0001", "person:a")
		if err == nil || got != nil {
			t.Errorf("%s: %+v %v", name, got, err)
			continue
		}
		if strings.Contains(err.Error(), "mark-5d1e") {
			t.Errorf("%s: 오류에 값이 있음: %v", name, err)
		}
	}
	if _, err := client(t, respond(404, `{"code":"unknown_proposal"}`)).Evidence(ctx, "prop-0001", "person:a"); !errors.Is(err, approval.ErrUnknownProposal) {
		t.Errorf("404: %v", err)
	}
}
