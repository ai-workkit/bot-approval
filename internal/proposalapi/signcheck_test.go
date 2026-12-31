package proposalapi

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/internal/service"
	"github.com/ai-workkit/bot-approval/reqauth"
)

const (
	headSHA   = "0123456789abcdef0123456789abcdef01234567"
	goodCheck = `{"proposal_id":"prop-0001","action_type_version":"0123456789abcdef","checked":["repo_allowed"],"refused":"","current_sha":"` + headSHA + `","stale":false}`
)

func TestCheckSign_SignsAndReads(t *testing.T) {
	var caller, line string
	var verifyErr error
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		line = r.Method + " " + r.RequestURI
		caller, verifyErr = reqauth.Verify(map[string][]reqauth.Key{Caller: {testKey(t)}}, r, nil, time.Now())
		_, _ = io.WriteString(w, strings.Replace(goodCheck, `"stale"`, `"at":1,"stale"`, 1))
	})
	got, err := c.CheckSign(ctx, "prop-0001")
	want := service.SignCheck{Version: "0123456789abcdef", CurrentSHA: headSHA, Checked: []string{"repo_allowed"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if verifyErr != nil || caller != "approval" || line != "GET /v1/proposals/prop-0001/sign-check" {
		t.Fatalf("요청: %q %q %v", line, caller, verifyErr)
	}
}

func TestCheckSign_ReadsRefusalAndNoCommit(t *testing.T) {
	body := strings.NewReplacer(`"refused":""`, `"refused":"repo_allowed"`, headSHA, "").Replace(goodCheck)
	got, err := client(t, respond(200, body)).CheckSign(ctx, "prop-0001")
	if err != nil || got.Refused != "repo_allowed" || got.CurrentSHA != "" {
		t.Fatalf("%+v %v", got, err)
	}
}

// 200이고 모든 값이 갖춰진 신선한 답만 쓴다. 나머지는 확인하지 못한 것이다.
func TestCheckSign_Refuses(t *testing.T) {
	edit := func(old, new string) string {
		if !strings.Contains(goodCheck, old) {
			t.Fatalf("바꿀 값이 없음: %s", old)
		}
		return strings.Replace(goodCheck, old, new, 1)
	}
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"인증 거부":            {401, goodCheck},
		"이 API가 없는 온톨로지":   {404, goodCheck},
		"리다이렉트":            {307, goodCheck},
		"판정하지 못함":          {503, `{"code":"check_unavailable"}`},
		"다른 2xx":           {202, goodCheck},
		"신선하지 않음":          {200, edit(`"stale":false`, `"stale":true`)},
		"stale 없음":         {200, edit(`,"stale":false`, ``)},
		"다른 제안":            {200, edit(`prop-0001`, `prop-0002`)},
		"proposal_id 없음":   {200, edit(`"proposal_id":"prop-0001",`, ``)},
		"버전 없음":            {200, edit(`"action_type_version":"0123456789abcdef",`, ``)},
		"checked 없음":       {200, edit(`"checked":["repo_allowed"],`, ``)},
		"checked null":     {200, edit(`["repo_allowed"]`, `null`)},
		"refused 없음":       {200, edit(`"refused":"",`, ``)},
		"current_sha 없음":   {200, edit(`"current_sha":"`+headSHA+`",`, ``)},
		"current_sha null": {200, edit(`"`+headSHA+`"`, `null`)},
		"중복 키":             {200, edit(`"refused":""`, `"refused":"repo_allowed","refused":""`)},
		"잘린 JSON":          {200, strings.TrimSuffix(goodCheck, "}")},
		"JSON 아님":          {200, "<html>"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := client(t, respond(tc.status, tc.body)).CheckSign(ctx, "prop-0001")
			if err == nil || !reflect.DeepEqual(got, service.SignCheck{}) {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

// 답이 없으면 클라이언트의 시간 제한에 오류로 끝난다. 호출한 쪽의 기한에 기대지 않는다.
func TestCheckSign_NoAnswer(t *testing.T) {
	c := client(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	})
	long, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if got, err := c.CheckSign(long, "prop-0001"); err == nil || long.Err() != nil {
		t.Fatalf("%+v %v, 호출한 쪽 기한 %v", got, err, long.Err())
	}
}
