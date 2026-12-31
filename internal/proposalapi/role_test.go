package proposalapi

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/reqauth"
)

var askedRoles = []string{"security-approver", "admin"}

// 요청 모양은 ontology api/openapi.yaml의 RoleCheck다. 모르는 필드를 거부하는 서버라 셋만 보낸다.
func TestRole_SignsAndAsks(t *testing.T) {
	var caller, line, contentType string
	var verifyErr error
	var body []byte
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		line, contentType = r.Method+" "+r.RequestURI, r.Header.Get("Content-Type")
		if body, verifyErr = io.ReadAll(r.Body); verifyErr == nil {
			caller, verifyErr = reqauth.Verify(map[string][]reqauth.Key{Caller: {testKey(t)}}, r, body, time.Now())
		}
		_, _ = w.Write([]byte(`{"allowed":true,"role":"admin","at":1}`))
	})
	role, err := c.Role(ctx, "person:123", askedRoles, "team:payments")
	if err != nil || role != "admin" {
		t.Fatalf("%q %v", role, err)
	}
	if verifyErr != nil || caller != "approval" || line != "POST /v1/authz/role-check" || contentType != "application/json" {
		t.Fatalf("요청: %q %q %q %v", line, caller, contentType, verifyErr)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"subject": "person:123", "roles": []any{"security-approver", "admin"}, "team": "team:payments"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("본문 %s", body)
	}
}

func TestRole_NotHeld(t *testing.T) {
	role, err := client(t, respond(200, `{"allowed":false,"role":""}`)).Role(ctx, "person:123", askedRoles, "")
	if err != nil || role != "" {
		t.Fatalf("%q %v", role, err)
	}
}

// 200이고 allowed가 참이며 물어본 역할일 때만 승인한다. 나머지는 판단하지 못한 오류다.
func TestRole_Refuses(t *testing.T) {
	const held = `{"allowed":true,"role":"admin"}`
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"형식 거부":        {400, held},
		"인증 거부":        {401, held},
		"다른 호출자":       {403, held},
		"경로 없음":        {404, held},
		"리다이렉트":        {307, held},
		"역할을 확인하지 못함":  {503, `{"code":"role_unavailable"}`},
		"다른 2xx":       {201, held},
		"allowed 없음":   {200, `{"role":"admin"}`},
		"allowed null": {200, `{"allowed":null,"role":"admin"}`},
		"allowed가 문자열": {200, `{"allowed":"true","role":"admin"}`},
		"role 없음":      {200, `{"allowed":true}`},
		"역할이 빔":        {200, `{"allowed":true,"role":""}`},
		"물어보지 않은 역할":   {200, `{"allowed":true,"role":"member"}`},
		"거짓인데 역할이 있음":  {200, `{"allowed":false,"role":"admin"}`},
		"중복 키":         {200, `{"allowed":false,"allowed":true,"role":"admin"}`},
		"잘린 JSON":      {200, strings.TrimSuffix(held, "}")},
		"JSON 뒤 글자":    {200, held + "x"},
		"JSON 아님":      {200, "<html>"},
		"상한 초과":        {200, held + strings.Repeat(" ", maxBodyBytes)},
	} {
		t.Run(name, func(t *testing.T) {
			role, err := client(t, respond(tc.status, tc.body)).Role(ctx, "person:123", askedRoles, "")
			if err == nil || role != "" || errors.Is(err, approval.ErrNotAllowed) {
				t.Fatalf("%q %v", role, err)
			}
		})
	}
}

// 답이 없으면 설정한 시간 제한(기본 2초)에 오류로 끝난다. 호출한 쪽의 기한에 기대지 않는다.
func TestRole_NoAnswer(t *testing.T) {
	c := client(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // 다 읽어야 서버가 끊긴 연결을 알아챈다
		<-r.Context().Done()
	})
	long, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	role, err := c.Role(long, "person:123", askedRoles, "")
	if err == nil || role != "" || long.Err() != nil {
		t.Fatalf("%q %v, 호출한 쪽 기한 %v", role, err, long.Err())
	}
}
