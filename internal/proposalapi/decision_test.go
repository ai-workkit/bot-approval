package proposalapi

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/internal/service"
	"github.com/ai-workkit/bot-approval/reqauth"
)

var decidedAt = time.Unix(1800000000, 999)

// 본문은 ontology api/openapi.yaml의 Decision이다. signed와 failed에는 actor를 적지 않는다.
func TestDecide_SignsAndSends(t *testing.T) {
	for name, tc := range map[string]struct {
		decision approval.Decision
		body     string
	}{
		"사람 승인": {approval.Decision{Kind: approval.EventApproval, Actor: "person:123", Role: "security-approver", At: decidedAt},
			`{"kind":"approval","actor":"person:123","role":"security-approver","at":1800000000}`},
		"정책 승인": {approval.Decision{Kind: approval.EventApproval, Actor: "policy:post_review_comment@v1", At: decidedAt},
			`{"kind":"approval","actor":"policy:post_review_comment@v1","at":1800000000}`},
		"거절": {approval.Decision{Kind: approval.EventRejected, Actor: "person:123", Role: "member", At: decidedAt},
			`{"kind":"rejected","actor":"person:123","role":"member","at":1800000000}`},
		"서명": {approval.Decision{Kind: approval.EventSigned, At: decidedAt}, `{"kind":"signed","at":1800000000}`},
		"실패": {approval.Decision{Kind: approval.EventFailed, Refusal: "sign_failed", At: decidedAt},
			`{"kind":"failed","refusal":"sign_failed","at":1800000000}`},
	} {
		t.Run(name, func(t *testing.T) {
			var caller, line, contentType, body string
			var verifyErr error
			c := client(t, func(w http.ResponseWriter, r *http.Request) {
				line, contentType = r.Method+" "+r.RequestURI, r.Header.Get("Content-Type")
				b, err := io.ReadAll(r.Body)
				body, verifyErr = string(b), err
				if err == nil {
					caller, verifyErr = reqauth.Verify(map[string][]reqauth.Key{Caller: {testKey(t)}}, r, b, time.Now())
				}
				_, _ = w.Write([]byte(`{"status":"pending"}`))
			})
			if err := c.Decide(ctx, "prop-0001", tc.decision); err != nil {
				t.Fatal(err)
			}
			if verifyErr != nil || caller != "approval" || line != "POST /v1/proposals/prop-0001/decisions" || contentType != "application/json" || body != tc.body {
				t.Fatalf("요청: %q %q %q %s %v", line, caller, contentType, body, verifyErr)
			}
		})
	}
}

// 계약에 있는 코드가 붙은 답만 거부다. 나머지는 다시 보내면 되는 오류다.
func TestDecide_RefusedOrRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		body    string
		refused string
	}{
		"형식 거부":             {400, `{"code":"bad_request","reason":"at은 유닉스 초여야 함"}`, "bad_request"},
		"없는 제안":             {404, `{"code":"unknown_proposal"}`, "unknown_proposal"},
		"접수 때 거부한 제안":       {409, `{"code":"proposal_closed"}`, "proposal_closed"},
		"본문이 큼":             {413, `{"code":"too_large"}`, "too_large"},
		"서명 거부":             {401, `{"code":"unauthorized"}`, ""},
		"다른 호출자":            {403, `{"code":"wrong_caller"}`, ""},
		"결정 기록 API가 없음":     {404, "404 page not found\n", ""},
		"다른 코드의 409":        {409, `{"code":"bad_request"}`, ""},
		"프록시의 400":          {400, "<html>", ""},
		"기록하지 못함":           {503, `{"code":"record_unavailable"}`, ""},
		"503에 붙은 거부 코드":     {503, `{"code":"bad_request"}`, ""},
		"리다이렉트":             {307, `{"status":"pending"}`, ""},
		"status 없는 200":     {200, `{}`, ""},
		"JSON이 아닌 200":      {200, "<html>", ""},
		"코드가 잘릴 만큼 큰 오류 본문": {400, strings.Repeat(" ", maxErrorBytes) + `{"code":"bad_request"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := client(t, respond(tc.status, tc.body)).Decide(ctx, "prop-0001", approval.Decision{Kind: approval.EventSigned, At: decidedAt})
			refused, ok := errors.AsType[*service.DecisionRefusedError](err)
			if err == nil || ok != (tc.refused != "") || ok && refused.Code != tc.refused {
				t.Fatalf("%v", err)
			}
		})
	}
}
