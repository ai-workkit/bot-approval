package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ai-workkit/bot-approval/defs"
	"github.com/ai-workkit/bot-approval/internal/service"
	"github.com/ai-workkit/bot-approval/reqauth"
	"github.com/ai-workkit/bot-approval/signature"
)

const (
	alice = "U0001"
	bob   = "U0002"
	carol = "U0003" // 제안을 요청한 사람
	dave  = "U0004"

	// defs/actions.json에 고정한 버전이다.
	createVersion = "6aa4853a8d67f1db"
	closeVersion  = "4f39ec8b744ccb03"

	rulesJSON  = `{"create_issue":{"min_approvals":2,"skip_sign_rules":true},"close_issue":{"min_approvals":2}}`
	usersJSON  = `{"T0001/U0001":"person:alice","T0001/U0002":"person:bob","T0001/U0003":"person:carol","T0001/U0004":"person:dave"}`
	ownersJSON = `{"jira_project_owners":{"PROJ":"team:devex"},"repo_owned_by":{"ai-workkit/bot-guard":"team:devex","ai-workkit/other":"team:other"}}`

	reasonMark = "reason-mark-7f3a"
	paramMark  = "param-mark-91c2"
)

// harness는 실행 파일 하나와 가짜 제안 원본, 가짜 OTLP 수집기, 설정 파일을 만든다.
type harness struct {
	t         *testing.T
	bin       string
	env       map[string]string
	outbox    string
	seed      []byte
	secrets   []string // 로그와 DB에 없어야 하는 값
	keys      map[string]reqauth.Key
	expires   int64
	mu        sync.Mutex
	reason    string
	badOrigin error               // 원본이 받은 요청의 서명 오류
	members   map[string][]string // 팀 → 구성원. 가짜 역할 확인 API가 씀
	rolesDown bool
	signCheck string            // 서명 직전 확인 API의 답. 비면 404
	down      bool              // 결정 기록 API가 503으로 답함
	decisions []string          // 결정 기록 API가 받은 본문. 503으로 답한 것은 빠짐
	evidence  map[string]string // viewer → 그 사람에게 보이는 근거. 없는 사람이 물으면 503
	traces    atomic.Int32
}

func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func build(t *testing.T) string {
	t.Helper()
	if bin := os.Getenv("TEST_GATE_BIN"); bin != "" { // tests/image.sh가 이미지 안의 실행 파일을 가리킨다
		return bin
	}
	bin := filepath.Join(t.TempDir(), "approval-gate")
	out, err := exec.Command("go", "build", "-race", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("빌드: %v\n%s", err, out)
	}
	return bin
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, bin: build(t), keys: map[string]reqauth.Key{}, expires: time.Now().Add(time.Hour).Unix(), reason: reasonMark,
		members: map[string][]string{
			"team:devex": {"person:alice", "person:bob", "person:carol", "person:dave"}, "team:other": {"person:dave"},
		}}
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	h.outbox = newOutbox(t)

	seed, ontologyKey, runtimeKey, apiKey := randomHex(t), randomHex(t), randomHex(t), randomHex(t)
	h.secrets = []string{seed, ontologyKey, runtimeKey, apiKey}
	var err error
	if h.seed, err = hex.DecodeString(seed); err != nil {
		t.Fatal(err)
	}
	for caller, text := range map[string]string{
		service.CallerOntology: ontologyKey, service.CallerRuntime: runtimeKey, "approval": apiKey,
	} {
		if h.keys[caller], err = reqauth.ParseKey(text); err != nil {
			t.Fatal(err)
		}
	}

	origin := httptest.NewTLSServer(http.HandlerFunc(h.serveOrigin))
	t.Cleanup(origin.Close)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.traces.Add(1)
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(collector.Close)

	h.env = map[string]string{
		"APPROVAL_LISTEN":                "127.0.0.1:0",
		"APPROVAL_STORE":                 "sqlite",
		"APPROVAL_SQLITE_PATH":           filepath.Join(dir, "approval.db"),
		"APPROVAL_KEY_ID":                "k1",
		"APPROVAL_SEED_FILE":             write("seed", seed+"\n"),
		"APPROVAL_MAX_TTL_SECS":          "3600",
		"APPROVAL_RULES_FILE":            write("rules.json", rulesJSON),
		"APPROVAL_USERS_FILE":            write("users.json", usersJSON),
		"APPROVAL_OWNERS_FILE":           write("owners.json", ownersJSON),
		"APPROVAL_SLACK_APP_ID":          "A0001",
		"APPROVAL_CALLER_KEYS_ENV":       "TEST_CALLER_KEYS",
		"TEST_CALLER_KEYS":               `{"ontology":["` + ontologyKey + `"],"runtime":["` + runtimeKey + `"]}`,
		"APPROVAL_PROPOSAL_API_URL":      origin.URL,
		"APPROVAL_PROPOSAL_API_KEY_FILE": write("api-key", apiKey),
		"APPROVAL_PROPOSAL_API_CA_FILE": write("ca.pem", string(pem.EncodeToMemory(
			&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw}))),
		"APPROVAL_OUTBOX_DIR":      h.outbox,
		"APPROVAL_OTLP_TRACES_URL": collector.URL + "/v1/traces",
	}
	return h
}

func newOutbox(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func (h *harness) setReason(s string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reason = s
}

// originIssues는 가짜 온톨로지에 있는 이슈다. close-<이름> 제안이 issue:<이름>을 닫는다.
var originIssues = map[string]string{
	"owned": `{"id":"issue:owned","tracker":"github","key":"ai-workkit/bot-guard#1","repo":"ai-workkit/bot-guard","stale":false}`,
	"jira":  `{"id":"issue:jira","tracker":"jira","key":"PROJ-12","repo":"","stale":false}`,
	"other": `{"id":"issue:other","tracker":"github","key":"ai-workkit/other#1","repo":"ai-workkit/other","stale":false}`,
	"stale": `{"id":"issue:stale","tracker":"github","key":"ai-workkit/bot-guard#2","repo":"ai-workkit/bot-guard","stale":true}`,
}

// serveRoleCheck는 ontology의 POST /v1/authz/role-check처럼 답한다. member만 안다.
func (h *harness) serveRoleCheck(w http.ResponseWriter, body []byte) {
	var ask struct {
		Subject string   `json:"subject"`
		Roles   []string `json:"roles"`
		Team    string   `json:"team"`
	}
	switch err := json.Unmarshal(body, &ask, json.RejectUnknownMembers(true)); {
	case h.rolesDown:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code":"role_unavailable"}`)
	case err != nil || len(ask.Roles) == 0 || ask.Team == "":
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":"bad_request"}`)
	case slices.Contains(ask.Roles, "member") && slices.Contains(h.members[ask.Team], ask.Subject):
		_, _ = io.WriteString(w, `{"allowed":true,"role":"member"}`)
	default:
		_, _ = io.WriteString(w, `{"allowed":false,"role":""}`)
	}
}

// setRoles는 역할 확인 API의 상태를 바꾼다.
func (h *harness) setRoles(down bool, devex ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rolesDown, h.members["team:devex"] = down, devex
}

// serveOrigin은 가짜 제안 API, 이슈 조회 API, 역할 확인 API다. 인자는 정의와 다른 순서로 준다.
func (h *harness) serveOrigin(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	body, readErr := io.ReadAll(r.Body)
	caller, err := reqauth.Verify(map[string][]reqauth.Key{"approval": {h.keys["approval"]}}, r, body, time.Now())
	if err = errors.Join(readErr, err); err != nil || caller != "approval" {
		h.badOrigin = errors.Join(h.badOrigin, err)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v1/authz/role-check" {
		h.serveRoleCheck(w, body)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v1/proposals/prop-0001/decisions" {
		if h.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"record_unavailable"}`)
			return
		}
		h.decisions = append(h.decisions, string(body))
		_, _ = io.WriteString(w, `{"status":"pending"}`)
		return
	}
	if name, ok := strings.CutPrefix(r.URL.Path, "/v1/issues/issue:"); ok && originIssues[name] != "" {
		_, _ = io.WriteString(w, originIssues[name])
		return
	}
	if name, ok := strings.CutPrefix(r.URL.Path, "/v1/proposals/close-"); ok {
		_, _ = io.WriteString(w, `{"proposal_id":"close-`+name+`","action_type":"close_issue","action_type_version":"`+closeVersion+`",`+
			`"target":"issue:`+name+`","params":{"issue":"issue:`+name+`"},"attachments":[],"reason":"고침","bound_sha":"",`+
			`"requested_by":"bot:ops-board","on_behalf_of":"person:carol","expires_at":`+strconv.FormatInt(h.expires, 10)+
			`,"traceparent":"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}`)
		return
	}
	if r.URL.Path == "/v1/proposals/review-1" {
		_, _ = io.WriteString(w, `{"proposal_id":"review-1","action_type":"post_review_comment","action_type_version":"`+reviewVersion+`",`+
			`"target":"pr:1","params":{"pr":"pr:1","head_sha":"`+reviewSHA+`","comments":"comments.json","summary":"요약"},`+
			`"attachments":[{"name":"comments.json","sha256":"`+strings.Repeat("0", 64)+`","size":2}],"reason":"리뷰","bound_sha":"`+reviewSHA+`",`+
			`"requested_by":"bot:review-bot","on_behalf_of":"person:carol","expires_at":`+strconv.FormatInt(h.expires, 10)+
			`,"traceparent":"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}`)
		return
	}
	if h.signCheck != "" && (r.URL.Path == "/v1/proposals/prop-0001/sign-check" || r.URL.Path == "/v1/proposals/review-1/sign-check") {
		_, _ = io.WriteString(w, h.signCheck)
		return
	}
	if r.URL.Path != "/v1/proposals/prop-0001" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	evidence := ""
	if r.URL.Query().Has("viewer") {
		shown, ok := h.evidence[r.URL.Query().Get("viewer")]
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"code":"proposal_unavailable"}`)
			return
		}
		evidence = `,"evidence":` + shown
	}
	_, _ = io.WriteString(w, `{"proposal_id":"prop-0001","action_type":"create_issue","action_type_version":"`+createVersion+`",`+
		`"target":"ai-workkit/bot-guard","params":{"labels":["p1"],"title":"`+paramMark+`","container":"ai-workkit/bot-guard","tracker":"github"},"attachments":[],`+
		`"reason":"`+h.reason+`","bound_sha":"","requested_by":"bot:ops-board","on_behalf_of":"person:carol",`+
		`"expires_at":`+strconv.FormatInt(h.expires, 10)+`,"traceparent":"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"`+evidence+`}`)
}

// logBuffer는 표준 오류를 모으고 listening 줄의 주소를 알린다.
type logBuffer struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	addr chan string
	sent bool
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf.Write(p)
	lines := strings.Split(l.buf.String(), "\n")
	for _, line := range lines[:len(lines)-1] {
		var v struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if !l.sent && json.Unmarshal([]byte(line), &v) == nil && v.Msg == "listening" {
			l.sent = true
			l.addr <- v.Addr
		}
	}
	return len(p), nil
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type process struct {
	h      *harness
	cmd    *exec.Cmd
	log    *logBuffer
	url    string
	exited chan error
}

func (h *harness) command(env map[string]string) *exec.Cmd {
	cmd := exec.Command(h.bin)
	cmd.Env = []string{}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd
}

func (h *harness) start(env map[string]string) *process {
	h.t.Helper()
	p := &process{h: h, cmd: h.command(env), log: &logBuffer{addr: make(chan string, 1)}, exited: make(chan error, 1)}
	p.cmd.Stderr = p.log
	if err := p.cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	go func() { p.exited <- p.cmd.Wait() }()
	h.t.Cleanup(func() { _ = p.cmd.Process.Kill() })
	select {
	case addr := <-p.log.addr:
		p.url = "http://" + addr
	case err := <-p.exited:
		h.t.Fatalf("시작 실패: %v\n%s", err, p.log)
	case <-time.After(30 * time.Second):
		h.t.Fatalf("listening 로그가 없음\n%s", p.log)
	}
	return p
}

// stop은 SIGTERM으로 끝내고 종료 코드 0을 확인한다.
func (p *process) stop() {
	p.h.t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		p.h.t.Fatal(err)
	}
	select {
	case err := <-p.exited:
		if err != nil {
			p.h.t.Fatalf("종료: %v\n%s", err, p.log)
		}
	case <-time.After(30 * time.Second):
		p.h.t.Fatalf("끝나지 않음\n%s", p.log)
	}
}

// send는 서명한 요청을 보낸다. 시험 goroutine이 아닌 곳에서도 부른다.
func (p *process) send(caller, path, body string) (int, string, error) {
	return p.request(http.MethodPost, caller, path, body)
}

func (p *process) request(method, caller, path, body string) (int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, p.url+path, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	reqauth.Sign(req, []byte(body), caller, p.h.keys[caller], time.Now())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	b, err := io.ReadAll(res.Body)
	return res.StatusCode, string(b), errors.Join(err, res.Body.Close())
}

func (p *process) propose() (int, string) {
	p.h.t.Helper()
	return p.proposeID("prop-0001")
}

func (p *process) proposeID(id string) (int, string) {
	p.h.t.Helper()
	code, body, err := p.send(service.CallerOntology, "/v1/proposals", `{"proposal_id":"`+id+`"}`)
	if err != nil {
		p.h.t.Fatal(err)
	}
	return code, body
}

// approveBody는 고정 payload에서 사용자와 버튼 값만 바꾼다.
func (h *harness) approveBody(user, value string) string {
	h.t.Helper()
	b, err := os.ReadFile("../../internal/service/testdata/interaction.json")
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.NewReplacer(`"U0001"`, `"`+user+`"`, "__VALUE__", value).Replace(string(b))
}

func (p *process) approve(user, value string) (int, string) {
	p.h.t.Helper()
	code, body, err := p.send(service.CallerRuntime, "/v1/interactions", p.h.approveBody(user, value))
	if err != nil {
		p.h.t.Fatal(err)
	}
	return code, body
}

func want(t *testing.T, code int, body string, wantCode int, wantBody string) {
	t.Helper()
	if code != wantCode || body != wantBody {
		t.Fatalf("%d %s, 원하는 값 %d %s", code, body, wantCode, wantBody)
	}
}

func buttonValue(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		ProposalID string `json:"proposal_id"`
		CardSHA256 string `json:"card_sha256"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.CardSHA256 == "" {
		t.Fatalf("접수 응답 %s %v", body, err)
	}
	return v.CardSHA256 + ":" + v.ProposalID
}

func documents(t *testing.T, dir string) [][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func (h *harness) verify(doc []byte) signature.Payload {
	h.t.Helper()
	files, err := service.LoadFiles(defs.ActionsJSON, h.env["APPROVAL_RULES_FILE"], h.env["APPROVAL_USERS_FILE"], h.env["APPROVAL_OWNERS_FILE"])
	if err != nil {
		h.t.Fatal(err)
	}
	signer, err := signature.New(signature.Config{KeyID: "k1", Seed: h.seed, MaxTTL: time.Hour})
	if err != nil {
		h.t.Fatal(err)
	}
	v, err := signature.NewVerifier(signature.VerifierConfig{
		Keys: map[string]string{"k1": signer.PublicKey()}, MinApprovers: 2, MaxTTL: time.Hour, Actions: files.Actions,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	got, err := v.Verify(doc, time.Now())
	if err != nil {
		h.t.Fatal(err)
	}
	return got.Payload
}

// flow는 접수부터 재시작을 거쳐 승인 문서 발급까지 돌리고 두 실행의 로그를 돌려준다.
func flow(t *testing.T, h *harness) string {
	t.Helper()
	p := h.start(h.env)
	code, first := p.propose()
	if code != 201 {
		t.Fatalf("접수 %d %s\n%s", code, first, p.log)
	}
	code, again := p.propose()
	want(t, code, again, 200, first)
	value := buttonValue(t, first)

	code, body := p.approve(carol, value)
	want(t, code, body, 200, `{"outcome":"refused","code":"self_approval","approvals":0,"required":2}`)
	code, body = p.approve(alice, value)
	want(t, code, body, 200, `{"outcome":"recorded","code":"","approvals":1,"required":2}`)
	code, body = p.approve(alice, value)
	want(t, code, body, 200, `{"outcome":"refused","code":"duplicate_click","approvals":1,"required":2}`)
	p.stop()
	firstLog := p.log.String()

	p = h.start(h.env)
	h.setReason("바뀐 이유")
	code, body = p.approve(bob, value)
	want(t, code, body, 409, `{"code":"proposal_changed"}`)
	h.setReason(reasonMark)
	code, body = p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"signed","code":"","approvals":2,"required":2}`)

	docs := documents(t, h.outbox)
	if len(docs) != 1 {
		t.Fatalf("문서 %d개", len(docs))
	}
	payload := h.verify(docs[0])
	if got := strings.Join(payload.Approvers, ","); got != "person:alice,person:bob" {
		t.Fatalf("승인자 %s", got)
	}
	var names []string
	for _, param := range payload.Params {
		names = append(names, param.Name())
	}
	if got := strings.Join(names, ","); got != "tracker,container,title,labels" {
		t.Fatalf("params 순서 %s", got)
	}
	code, body = p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"refused","code":"already_executed","approvals":2,"required":2}`)
	if len(documents(t, h.outbox)) != 1 {
		t.Fatal("문서가 늘어남")
	}
	p.stop()
	if h.badOrigin != nil {
		t.Fatalf("제안 API 요청 서명: %v", h.badOrigin)
	}
	if h.traces.Load() == 0 {
		t.Fatal("span을 내보내지 않음")
	}
	return firstLog + p.log.String()
}

func TestBinary_ProposeApproveSign(t *testing.T) {
	flow(t, newHarness(t))
}

// 쿠버네티스 볼륨의 폴더는 다른 사용자도 읽을 수 있어 그대로는 시작하지 않는다. 그 안에 만든 폴더에서는 시작한다.
func TestBinary_PrepareOutbox(t *testing.T) {
	h := newHarness(t)
	volume := t.TempDir()
	if err := os.Chmod(volume, 0o777); err != nil {
		t.Fatal(err)
	}
	h.env["APPROVAL_OUTBOX_DIR"] = volume
	if out, err := h.command(h.env).CombinedOutput(); err == nil || !strings.Contains(string(out), "다른 사용자 권한이 없는 폴더여야 함") {
		t.Fatalf("다른 사용자가 읽는 폴더로 시작함: %v\n%s", err, out)
	}

	h.outbox = filepath.Join(volume, "documents")
	h.env["APPROVAL_OUTBOX_DIR"] = h.outbox
	prepare := func(args ...string) (int, string) {
		t.Helper()
		cmd := h.command(h.env)
		cmd.Args = append(cmd.Args, args...)
		out, err := cmd.CombinedOutput()
		if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), string(out)
	}
	for range 2 { // 파드가 다시 뜨면 폴더가 이미 있다
		if code, out := prepare("prepare-outbox"); code != 0 {
			t.Fatalf("prepare-outbox %d\n%s", code, out)
		}
	}
	info, err := os.Stat(h.outbox)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("폴더 %v %v", info, err)
	}
	for _, args := range [][]string{{"prepare"}, {"prepare-outbox", "x"}} {
		if code, out := prepare(args...); code != exitConfig {
			t.Errorf("%q: %d\n%s", args, code, out)
		}
	}
	flow(t, h)
}

// 온톨로지에서 읽은 이슈의 소유 팀 구성원만 close_issue를 승인할 수 있다.
func TestBinary_CloseIssue(t *testing.T) {
	h := newHarness(t)
	p := h.start(h.env)
	card := func(name string) string {
		t.Helper()
		code, body := p.proposeID("close-" + name)
		if code != 201 {
			t.Fatalf("%s 접수 %d %s\n%s", name, code, body, p.log)
		}
		return buttonValue(t, body)
	}
	recorded := `{"outcome":"recorded","code":"","approvals":1,"required":2}`
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"jira", 200, recorded},
		{"other", 200, `{"outcome":"refused","code":"not_allowed","approvals":0,"required":2}`},
		{"missing", 200, `{"outcome":"refused","code":"owner_unknown","approvals":0,"required":2}`},
		{"stale", 503, `{"code":"role_unavailable"}`},
	} {
		if code, body := p.approve(alice, card(tc.name)); code != tc.code || body != tc.body {
			t.Errorf("%s: %d %s, 원하는 값 %d %s", tc.name, code, body, tc.code, tc.body)
		}
	}

	value := card("owned")
	code, body := p.approve(alice, value)
	want(t, code, body, 200, recorded)
	code, body = p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"signed","code":"","approvals":2,"required":2}`)
	docs := documents(t, h.outbox)
	if len(docs) != 1 {
		t.Fatalf("문서 %d개", len(docs))
	}
	if got := h.verify(docs[0]); got.Action != "close_issue" || got.Target != "issue:owned" {
		t.Fatalf("승인 문서 %s %s", got.Action, got.Target)
	}
	p.stop()
	if h.badOrigin != nil {
		t.Fatalf("온톨로지 요청 서명: %v", h.badOrigin)
	}
}

// 역할은 클릭할 때마다 온톨로지에 묻는다. 회수한 역할과 무응답은 재시작 없이 바로 거부된다.
func TestBinary_RoleCheck(t *testing.T) {
	h := newHarness(t)
	p := h.start(h.env)
	code, body := p.propose()
	if code != 201 {
		t.Fatalf("접수 %d %s\n%s", code, body, p.log)
	}
	value := buttonValue(t, body)
	code, body = p.approve(alice, value)
	want(t, code, body, 200, `{"outcome":"recorded","code":"","approvals":1,"required":2}`)

	h.setRoles(false, "person:alice")
	code, body = p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"refused","code":"not_allowed","approvals":1,"required":2}`)
	h.setRoles(true, "person:alice", "person:bob")
	code, body = p.approve(bob, value)
	want(t, code, body, 503, `{"code":"role_unavailable"}`)
	if n := len(documents(t, h.outbox)); n != 0 {
		t.Fatalf("문서 %d개", n)
	}

	h.setRoles(false, "person:alice", "person:bob")
	code, body = p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"signed","code":"","approvals":2,"required":2}`)
	p.stop()
	if h.badOrigin != nil {
		t.Fatalf("온톨로지 요청 서명: %v", h.badOrigin)
	}
}

// sign_check를 켠 액션은 마지막 승인 때도 온톨로지에 다시 묻는다. 이 API가 없는 온톨로지에서는 승인되지 않는다.
func TestBinary_SignCheck(t *testing.T) {
	h := newHarness(t)
	rules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rules, []byte(`{"create_issue":{"min_approvals":2,"sign_check":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env["APPROVAL_RULES_FILE"] = rules
	answer := func(refused string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.signCheck = `{"proposal_id":"prop-0001","action_type_version":"` + createVersion + `","checked":["container_allowed","no_open_duplicate","no_customer_data"],` +
			`"refused":"` + refused + `","current_sha":"","stale":false}`
	}
	p := h.start(h.env)
	code, body := p.propose()
	if code != 201 {
		t.Fatalf("접수 %d %s\n%s", code, body, p.log)
	}
	value := buttonValue(t, body)
	code, body = p.approve(alice, value)
	want(t, code, body, 503, `{"code":"sign_check_unavailable"}`)
	answer("")
	code, body = p.approve(alice, value)
	want(t, code, body, 200, `{"outcome":"recorded","code":"","approvals":1,"required":2}`)
	answer("no_open_duplicate")
	code, body = p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"refused","code":"sign_rule_refused","approvals":1,"required":2}`)
	if n := len(documents(t, h.outbox)); n != 0 {
		t.Fatalf("문서 %d개", n)
	}
	answer("")
	code, body = p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"signed","code":"","approvals":2,"required":2}`)
	p.stop()
	if h.badOrigin != nil {
		t.Fatalf("온톨로지 요청 서명: %v", h.badOrigin)
	}
}

const (
	reviewVersion = "a664643c393e7804"
	reviewSHA     = "0123456789abcdef0123456789abcdef01234567"
)

// 정책 승인 액션을 켜도 온톨로지가 첨부를 읽는 규칙을 돌리지 못하는 동안은 서명하지 않는다. 모두 돌린 답에만 서명한다.
func TestBinary_PolicySignsOnlyAfterEveryRule(t *testing.T) {
	h := newHarness(t)
	rules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rules, []byte(`{"post_review_comment":{"min_approvals":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env["APPROVAL_RULES_FILE"], h.env["APPROVAL_ENVELOPE_API"] = rules, "true"
	p := h.start(h.env)
	try := func(checked string, stale bool, wantCode int, wantBody string) {
		t.Helper()
		h.mu.Lock()
		h.signCheck = `{"proposal_id":"review-1","action_type_version":"` + reviewVersion + `","checked":` + checked +
			`,"refused":"","current_sha":"` + reviewSHA + `","stale":` + strconv.FormatBool(stale) + `}`
		h.mu.Unlock()
		code, body := p.proposeID("review-1")
		if code != wantCode || !strings.Contains(body, wantBody) {
			t.Fatalf("%d %s, 원하는 값 %d %s\n%s", code, body, wantCode, wantBody, p.log)
		}
	}
	envelope := func() int {
		t.Helper()
		code, _, err := p.request(http.MethodGet, service.CallerRuntime, "/v1/approvals/review-1/envelope", "")
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	const all = `["pr_of_run","head_sha_current","paths_changed","comment_count","once_per_run"]`
	try(`["pr_of_run","head_sha_current","once_per_run"]`, false, 503, `"proposal_unavailable"`) // 지금 온톨로지의 답
	try(all, true, 503, `"proposal_unavailable"`)
	if code := envelope(); code != 409 {
		t.Fatalf("서명하지 않은 제안의 문서 %d", code)
	}
	try(all, false, 200, `"proposal_id":"review-1"`)
	if code := envelope(); code != 200 || len(documents(t, h.outbox)) != 0 {
		t.Fatalf("문서 %d, 폴더로 간 문서 %d개", code, len(documents(t, h.outbox)))
	}
	p.stop()
	if h.badOrigin != nil {
		t.Fatalf("온톨로지 요청 서명: %v", h.badOrigin)
	}
}

// waitDecisions는 결정 기록 API가 받은 본문이다. n개가 될 때까지 기다린다.
func (h *harness) waitDecisions(n int) []string {
	deadline := time.Now().Add(20 * time.Second)
	for {
		h.mu.Lock()
		bodies := slices.Clone(h.decisions)
		h.mu.Unlock()
		if len(bodies) >= n || time.Now().After(deadline) {
			return bodies
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// decided는 결정 기록 API가 받은 결정의 종류와 사람이다. n개가 될 때까지 기다린다.
func (h *harness) decided(n int) []string {
	h.t.Helper()
	var out []string
	for _, body := range h.waitDecisions(n) {
		var d struct {
			Kind  string `json:"kind"`
			Actor string `json:"actor"`
			Role  string `json:"role"`
			At    int64  `json:"at"`
		}
		if err := json.Unmarshal([]byte(body), &d, json.RejectUnknownMembers(true)); err != nil || d.At < time.Now().Add(-time.Hour).Unix() {
			h.t.Fatalf("결정 본문 %s %v", body, err)
		}
		out = append(out, strings.TrimSpace(d.Kind+" "+d.Actor+" "+d.Role))
	}
	return out
}

func (h *harness) setDown(down bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.down = down
}

var allDecisions = []string{"approval person:alice member", "approval person:bob member", "signed"}

// 온톨로지가 결정을 기록하지 못하는 동안에도 승인 문서가 나가고, 다시 시작하면 밀린 결정을 보낸다.
func TestBinary_SendsDecisionsAfterRestart(t *testing.T) {
	h := newHarness(t)
	h.env["APPROVAL_SEND_DECISIONS"] = "true"
	h.setDown(true)
	p := h.start(h.env)
	_, body := p.propose()
	value := buttonValue(t, body)
	p.approve(alice, value)
	code, body := p.approve(bob, value)
	want(t, code, body, 200, `{"outcome":"signed","code":"","approvals":2,"required":2}`)
	if n := len(documents(t, h.outbox)); n != 1 {
		t.Fatalf("문서 %d개", n)
	}
	p.stop()
	if !strings.Contains(p.log.String(), "결정을 보내지 못함") {
		t.Fatalf("실패 로그가 없음\n%s", p.log)
	}

	h.setDown(false)
	p = h.start(h.env)
	if got := h.decided(3); !slices.Equal(got, allDecisions) {
		t.Fatalf("결정 %v\n%s", got, p.log)
	}
	p.stop()
	p = h.start(h.env)
	p.stop()
	if got := h.decided(3); len(got) != 3 {
		t.Fatalf("끝난 결정을 다시 보냄: %v", got)
	}
}

// 켜지 않으면 보내지 않고 시작할 때 알린다. 나중에 켜면 그동안의 결정을 보낸다.
func TestBinary_DecisionsOffByDefault(t *testing.T) {
	h := newHarness(t)
	flow(t, h)
	if got := h.decided(0); len(got) != 0 {
		t.Fatalf("켜지 않았는데 보냄: %v", got)
	}
	p := h.start(h.env)
	p.stop()
	if n := strings.Count(p.log.String(), "APPROVAL_SEND_DECISIONS"); n != 1 {
		t.Fatalf("알림 %d번\n%s", n, p.log)
	}
	h.env["APPROVAL_SEND_DECISIONS"] = "true"
	p = h.start(h.env)
	if got := h.decided(3); !slices.Equal(got, allDecisions) {
		t.Fatalf("결정 %v\n%s", got, p.log)
	}
	p.stop()
}

// 켠 실행 파일도 bot-guard가 실행하는 액션의 문서는 폴더로만 보내고, 끄면 조회 경로가 없다.
func TestBinary_EnvelopeAPI(t *testing.T) {
	h := newHarness(t)
	const path = "/v1/approvals/prop-0001/envelope"
	read := func(p *process, caller string) (int, string) {
		t.Helper()
		code, body, err := p.request(http.MethodGet, caller, path, "")
		if err != nil {
			t.Fatal(err)
		}
		return code, body
	}
	p := h.start(h.env)
	if code, body := read(p, service.CallerRuntime); code != 404 || strings.Contains(body, "code") {
		t.Fatalf("끈 경로가 답함: %d %s", code, body)
	}
	p.stop()

	h.env["APPROVAL_ENVELOPE_API"] = "true"
	flow(t, h)
	p = h.start(h.env)
	code, body := read(p, service.CallerRuntime)
	want(t, code, body, 404, `{"code":"no_envelope"}`)
	code, body = read(p, service.CallerOntology)
	want(t, code, body, 403, `{"code":"wrong_caller"}`)
	p.stop()
}

// 켜면 카드에서 고른 이유가 결정 기록까지 간다. 켜지 않으면 카드가 전과 같고 이유가 없다.
func TestBinary_RejectReasons(t *testing.T) {
	for _, on := range []bool{false, true} {
		h := newHarness(t)
		h.env["APPROVAL_SEND_DECISIONS"] = "true"
		wanted := `{"kind":"rejected","actor":"person:alice","role":"member",`
		action := []string{`"action_id":"approval.approve"`, `"action_id":"approval.reject"`}
		if on {
			h.env["APPROVAL_REJECT_REASONS"] = "true"
			wanted += `"refusal":"bad_timing",`
			action = append(action, `"value":"__VALUE__"`, `"selected_option":{"value":"bad_timing:__VALUE__"}`)
		}
		p := h.start(h.env)
		_, card := p.propose()
		if strings.Contains(card, "static_select") != on {
			t.Fatalf("켬 %v: %s", on, card)
		}
		body := strings.NewReplacer(action...).Replace(h.approveBody(alice, "__VALUE__"))
		body = strings.Replace(body, "__VALUE__", buttonValue(t, card), 1)
		code, got, err := p.send(service.CallerRuntime, "/v1/interactions", body)
		if err != nil {
			t.Fatal(err)
		}
		want(t, code, got, 200, `{"outcome":"rejected","code":"","approvals":0,"required":0}`)
		h.waitDecisions(1)
		p.stop()
		if len(h.decisions) != 1 || !strings.HasPrefix(h.decisions[0], wanted) {
			t.Fatalf("켬 %v: 결정 %v", on, h.decisions)
		}
	}
}

const evidenceMark = "evidence-mark-5d1e"

func (h *harness) setEvidence(viewer, severity string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.evidence[viewer] = `[{"state":"changed","type":"Alert","id":"alert:1","observed_at":"2026-12-31T00:05:00Z","stale":false,` +
		`"changed":["severity"],"omitted":[],"now":{"severity":"` + severity + `"},"then":{"severity":"low"}}]`
}

// 켜면 첫 클릭은 누른 사람이 볼 수 있는 근거를 보일 뿐 승인하지 않고, 그 글의 버튼을 눌러야 승인된다. 근거의 값은 로그와 DB에 남지 않는다.
func TestBinary_ShowEvidence(t *testing.T) {
	h := newHarness(t)
	h.env["APPROVAL_SHOW_EVIDENCE"] = "true"
	h.evidence = map[string]string{}
	h.setEvidence("person:alice", evidenceMark)
	h.setEvidence("person:bob", "bob-only")
	p := h.start(h.env)
	code, body := p.propose()
	if code != 201 || strings.Contains(body, evidenceMark) {
		t.Fatalf("접수 %d %s\n%s", code, body, p.log)
	}
	value := buttonValue(t, body)
	confirmValue := func(user, mark string) string {
		t.Helper()
		code, body := p.approve(user, value)
		var out struct {
			Outcome   string `json:"outcome"`
			Approvals int    `json:"approvals"`
			Message   struct {
				Blocks []struct {
					Elements []struct {
						Value string `json:"value"`
					} `json:"elements"`
				} `json:"blocks"`
			} `json:"ephemeral_message"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || code != 200 || out.Outcome != "confirm" || !strings.Contains(body, mark) {
			t.Fatalf("근거를 보이지 않음: %d %s\n%s", code, body, p.log)
		}
		blocks := out.Message.Blocks
		return blocks[len(blocks)-1].Elements[0].Value
	}
	first := confirmValue(alice, evidenceMark)
	code, body = p.approve(alice, first)
	want(t, code, body, 200, `{"outcome":"recorded","code":"","approvals":1,"required":2}`)
	second := confirmValue(bob, "bob-only")
	code, body = p.approve(bob, second)
	want(t, code, body, 200, `{"outcome":"signed","code":"","approvals":2,"required":2}`)
	docs := documents(t, h.outbox)
	if len(docs) != 1 || strings.Join(h.verify(docs[0]).Approvers, ",") != "person:alice,person:bob" {
		t.Fatalf("승인 문서 %s", docs)
	}
	p.stop()
	if h.badOrigin != nil {
		t.Fatalf("온톨로지 요청 서명: %v", h.badOrigin)
	}
	stored := p.log.String()
	paths, err := filepath.Glob(h.env["APPROVAL_SQLITE_PATH"] + "*")
	if err != nil || len(paths) == 0 {
		t.Fatalf("DB 파일 %v %v", paths, err)
	}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		stored += string(b)
	}
	if strings.Contains(stored, evidenceMark) || strings.Contains(stored, "bob-only") {
		t.Error("근거의 값이 로그나 DB에 있음")
	}
}

func TestBinary_LogsHideSecretsAndContent(t *testing.T) {
	h := newHarness(t)
	log := flow(t, h)
	if !strings.Contains(log, `"proposal_id":"prop-0001"`) {
		t.Fatalf("요청 로그가 없음: %s", log)
	}
	stored := log
	paths, err := filepath.Glob(h.env["APPROVAL_SQLITE_PATH"] + "*")
	if err != nil || len(paths) == 0 {
		t.Fatalf("DB 파일 %v %v", paths, err)
	}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		stored += string(b)
	}
	for _, mark := range append([]string{reasonMark, paramMark, "바뀐 이유"}, h.secrets...) {
		if strings.Contains(stored, mark) {
			t.Errorf("로그나 DB에 값이 있음: %s", mark)
		}
	}
}

func TestBinary_ExitCodes(t *testing.T) {
	h := newHarness(t)
	commaUsers := filepath.Join(t.TempDir(), "users.json")
	if err := os.WriteFile(commaUsers, []byte(strings.Replace(usersJSON, "person:alice", "person:kim,lee", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	policyRules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(policyRules, []byte(`{"post_review_comment":{"min_approvals":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		key, value string
		code       int
	}{
		"설정 오류":       {"APPROVAL_STORE", "memory", 2},
		"설정 파일 오류":    {"APPROVAL_RULES_FILE", "/nonexistent", 2},
		"쉼표가 든 승인자":   {"APPROVAL_USERS_FILE", commaUsers, 2},
		"정책 승인 액션을 켬": {"APPROVAL_RULES_FILE", policyRules, 2},
		"소유 팀 파일 없음":  {"APPROVAL_OWNERS_FILE", "", 2},
		"평문 원본 주소":    {"APPROVAL_PROPOSAL_API_URL", "http://ontology.internal", 2},
		"저장소 열기 실패":   {"APPROVAL_SQLITE_PATH", "/nonexistent/a.db", 1},
		"폴더 없음":       {"APPROVAL_OUTBOX_DIR", "/nonexistent", 1},
	} {
		env := map[string]string{}
		for k, v := range h.env {
			env[k] = v
		}
		env[tc.key] = tc.value
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, h.bin)
		cmd.Env = h.command(env).Env
		out, err := cmd.CombinedOutput()
		cancel()
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !ok || exit.ExitCode() != tc.code {
			t.Errorf("%s: %v, 원하는 종료 코드 %d\n%s", name, err, tc.code, out)
		}
	}
}
