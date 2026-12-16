package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/404-nan/lovemachine/internal/memory"
)

const (
	testToken = "test-token-0123456789-abcdefghijklmnop"
	testPass  = "kokoro-no-aikotoba-1"
)

type fixture struct {
	srv  *Server
	http *httptest.Server
	repo string
}

func newFixture(t *testing.T, think string) *fixture {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "mem")
	if err := memory.Init(repo); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("# 働き方\n止まらない。\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var f fixture
	f.repo = repo
	f.http = httptest.NewUnstartedServer(nil)
	f.http.StartTLS()
	srv, err := New(Options{
		PublicURL:       f.http.URL,
		MemoryRepo:      repo,
		StateDir:        filepath.Join(dir, "state"),
		Token:           testToken,
		HermesToken:     testHermesToken,
		OwnerPassphrase: testPass,
		ThinkCommand:    think,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	f.http.Config.Handler = srv.Handler()
	t.Cleanup(func() { f.http.Close(); _ = srv.Close() })
	return &f
}

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

func (f *fixture) session(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	hc := &http.Client{Transport: bearer{token: token, base: f.http.Client().Transport}}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: f.http.URL + "/mcp", HTTPClient: hc, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out map[string]any
	raw, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(raw, &out)
	if res.IsError {
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		return map[string]any{"error": b.String()}, true
	}
	return out, false
}

func TestRejectsWithoutToken(t *testing.T) {
	f := newFixture(t, "")
	resp, err := f.http.Client().Post(f.http.URL+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if h := resp.Header.Get("WWW-Authenticate"); !strings.Contains(h, "resource_metadata=") {
		t.Fatalf("WWW-Authenticate = %q, want resource_metadata", h)
	}
	resp, _ = f.http.Client().Get(f.http.URL + "/api/enter")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("api status = %d, want 401", resp.StatusCode)
	}
}

func TestTokenSessionEnterHandoffAndRepoLock(t *testing.T) {
	f := newFixture(t, "")
	cs := f.session(t, testToken)
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tl := range tools.Tools {
		have[tl.Name] = true
	}
	for _, want := range []string{"love_enter", "love_handoff", "love_think", "love_dev", "love_job", "love_work_next", "love_work_done", "memory_recall", "work_post"} {
		if !have[want] {
			t.Errorf("tool %s missing", want)
		}
	}
	out, isErr := call(t, cs, "love_enter", nil)
	if isErr || !strings.Contains(out["text"].(string), "止まらない") || !strings.Contains(out["text"].(string), "core.md") {
		t.Fatalf("love_enter = %v", out)
	}
	out, isErr = call(t, cs, "love_handoff", map[string]any{"summary": "入口を作った", "next": "外に開ける前に確認", "who": "Muse"})
	if isErr || !strings.Contains(out["entry"].(string), "source: token/Muse") {
		t.Fatalf("love_handoff = %v", out)
	}
	out, _ = call(t, cs, "love_enter", nil)
	if !strings.Contains(out["text"].(string), "入口を作った / 次: 外に開ける前に確認") {
		t.Fatalf("handoff not shown on enter: %v", out["text"])
	}
	if _, isErr := call(t, cs, "memory_read", map[string]any{"repo": "/etc", "file": "passwd"}); !isErr {
		t.Fatal("repo override must be rejected on the gateway")
	}
}

func TestWrongTokenRejected(t *testing.T) {
	f := newFixture(t, "")
	hc := &http.Client{Transport: bearer{token: "nope", base: f.http.Client().Transport}}
	resp, err := hc.Post(f.http.URL+"/api/dev", "application/json", strings.NewReader(`{"request":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func pkcePair() (verifier, challenge string) {
	verifier = randomToken(48)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestOAuthFlow(t *testing.T) {
	f := newFixture(t, "")
	hc := f.http.Client()
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	// discovery
	resp, err := hc.Get(f.http.URL + "/.well-known/oauth-protected-resource")
	if err != nil {
		t.Fatal(err)
	}
	var prm map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&prm)
	resp.Body.Close()
	if prm["resource"] != f.http.URL+"/mcp" {
		t.Fatalf("resource = %v", prm["resource"])
	}

	// DCR: 外部 http は拒否
	resp, _ = hc.Post(f.http.URL+"/register", "application/json", strings.NewReader(`{"client_name":"x","redirect_uris":["http://evil.example/cb"]}`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-loopback http redirect accepted: %d", resp.StatusCode)
	}
	resp, err = hc.Post(f.http.URL+"/register", "application/json", strings.NewReader(`{"client_name":"Claude","redirect_uris":["https://claude.ai/api/mcp/auth_callback","http://localhost/callback"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	clientID, _ := reg["client_id"].(string)
	if clientID == "" {
		t.Fatalf("register = %v", reg)
	}

	verifier, challenge := pkcePair()
	params := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {"http://localhost:4567/callback"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "state": {"st1"},
	}
	resp, _ = hc.Get(f.http.URL + "/authorize?" + params.Encode())
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("consent page status %d", resp.StatusCode)
	}
	resp.Body.Close()

	bad := url.Values{}
	for k, v := range params {
		bad[k] = v
	}
	bad.Set("passphrase", "wrong-passphrase-123")
	resp, _ = hc.PostForm(f.http.URL+"/authorize", bad)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong passphrase status %d", resp.StatusCode)
	}

	params.Set("passphrase", testPass)
	resp, _ = hc.PostForm(f.http.URL+"/authorize", params)
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || loc.Query().Get("state") != "st1" || loc.Port() != "4567" {
		t.Fatalf("authorize redirect = %d %v", resp.StatusCode, loc)
	}
	code := loc.Query().Get("code")

	tokenReq := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {"http://localhost:4567/callback"}, "code_verifier": {"x" + verifier[1:]}}
	resp, _ = hc.PostForm(f.http.URL+"/token", tokenReq)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong verifier accepted: %d", resp.StatusCode)
	}
	// code は一回きりなので、作り直す
	resp, _ = hc.PostForm(f.http.URL+"/authorize", params)
	resp.Body.Close()
	loc, _ = url.Parse(resp.Header.Get("Location"))
	tokenReq.Set("code", loc.Query().Get("code"))
	tokenReq.Set("code_verifier", verifier)
	resp, _ = hc.PostForm(f.http.URL+"/token", tokenReq)
	var tok map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	resp.Body.Close()
	access, _ := tok["access_token"].(string)
	refresh, _ := tok["refresh_token"].(string)
	if access == "" || refresh == "" {
		t.Fatalf("token = %v", tok)
	}

	cs := f.session(t, access)
	if _, isErr := call(t, cs, "love_dev", map[string]any{"request": "README を直す"}); isErr {
		t.Fatal("oauth access token should work")
	}
	jobs, _ := f.srv.jobs.List(5)
	if len(jobs) != 1 || jobs[0].From != "oauth:Claude" {
		t.Fatalf("job from = %+v", jobs)
	}

	// refresh は回転し、古いものは使えない
	resp, _ = hc.PostForm(f.http.URL+"/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status %d", resp.StatusCode)
	}
	resp, _ = hc.PostForm(f.http.URL+"/token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	var e map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&e)
	resp.Body.Close()
	if e["error"] != "invalid_grant" {
		t.Fatalf("reused refresh = %v", e)
	}
}

func TestPassphraseLockout(t *testing.T) {
	s, err := newOAuthStore(t.TempDir(), testPass, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxFailures; i++ {
		_ = s.checkPassphrase("nope")
	}
	if err := s.checkPassphrase(testPass); err != errLockedOut {
		t.Fatalf("err = %v, want lockout even with the right passphrase", err)
	}
	if _, err := newOAuthStore(t.TempDir(), "short", time.Now); err == nil {
		t.Fatal("short passphrase must be refused")
	}
}

func TestThinkAndDevQueue(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "think.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"考えた: $(head -c 20)\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, script)
	cs := f.session(t, testToken)

	out, isErr := call(t, cs, "love_think", map[string]any{"question": "料金はどうする", "wait_seconds": 10})
	job := out["job"].(map[string]any)
	if isErr || job["status"] != "done" || !strings.Contains(job["result"].(string), "考えた: 料金") {
		t.Fatalf("think = %v", out)
	}

	out, _ = call(t, cs, "love_dev", map[string]any{"title": "ログを直す", "request": "ログの出し方を直す。go test が通れば終わり"})
	id := out["job"].(map[string]any)["id"].(string)

	out, _ = call(t, cs, "love_work_next", map[string]any{"worker": "cue-vm"})
	taken := out["job"].(map[string]any)
	if taken["id"] != id || taken["worker"] != "token/cue-vm" {
		t.Fatalf("work_next = %v", out)
	}
	if out, isErr := call(t, cs, "love_work_done", map[string]any{"id": id, "worker": "muse-vm", "result": "x"}); !isErr {
		t.Fatalf("another worker closed the job: %v", out)
	}
	out, isErr = call(t, cs, "love_work_done", map[string]any{"id": id, "worker": "cue-vm", "result": "branch fix/log に push、go test 通過"})
	if isErr || out["job"].(map[string]any)["status"] != "done" {
		t.Fatalf("work_done = %v", out)
	}
	out, _ = call(t, cs, "love_work_next", nil)
	if out["job"] != nil {
		t.Fatalf("queue should be empty: %v", out)
	}
	if _, isErr := call(t, cs, "love_job", map[string]any{"id": "../../etc/passwd"}); !isErr {
		t.Fatal("bad job id must be rejected")
	}
	if _, isErr := call(t, cs, "love_dev", map[string]any{"request": "use ghp_" + strings.Repeat("a", 36)}); !isErr {
		t.Fatal("secret in a request must be rejected")
	}
}

func TestThinkQueuedForWorker(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "think.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"裏で考えた: $(head -c 20)\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, "") // 24時間の入口は考えない。票を積むだけ
	cs := f.session(t, testToken)
	out, isErr := call(t, cs, "love_think", map[string]any{"question": "料金はどうする"})
	job := out["job"].(map[string]any)
	if isErr || job["status"] != "queued" {
		t.Fatalf("think without command should queue: %v", out)
	}
	id := job["id"].(string)
	if out, _ := call(t, cs, "love_work_next", nil); out["job"] != nil {
		t.Fatalf("a dev worker must not take a think job: %v", out)
	}
	opts := WorkerOptions{URL: f.http.URL, Token: testToken, Name: "dev-laptop", ThinkCommand: script, Once: true, Client: f.http.Client()}
	if err := RunWorker(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	out, _ = call(t, cs, "love_job", map[string]any{"id": id})
	job = out["job"].(map[string]any)
	if job["status"] != "done" || !strings.Contains(job["result"].(string), "裏で考えた: 料金") || !strings.HasSuffix(job["worker"].(string), "/dev-laptop") {
		t.Fatalf("worker result = %v", out)
	}
	if err := RunWorker(context.Background(), opts); err != nil {
		t.Fatalf("empty queue must not be an error: %v", err)
	}
	bad := opts
	bad.Token = "wrong-token-0123456789-abcdefghijklmnop"
	if err := RunWorker(context.Background(), bad); err == nil {
		t.Fatal("wrong token must fail")
	}
}

func TestCheckWorkerURL(t *testing.T) {
	for _, ok := range []string{"https://love.example.ts.net", "http://127.0.0.1:8421", "http://localhost:8421/"} {
		if _, err := CheckWorkerURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://100.64.0.1:8420", "http://example.com", "ftp://x", "nope"} {
		if _, err := CheckWorkerURL(bad); err == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
}

func TestRESTAPI(t *testing.T) {
	f := newFixture(t, "")
	hc := &http.Client{Transport: bearer{token: testToken, base: f.http.Client().Transport}}
	resp, err := hc.Post(f.http.URL+"/api/handoff", "application/json", strings.NewReader(`{"summary":"VMから入れた","who":"Cue"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("handoff status %d", resp.StatusCode)
	}
	resp, _ = hc.Get(f.http.URL + "/api/enter")
	var out map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if !strings.Contains(out["text"], "VMから入れた") {
		t.Fatalf("enter = %v", out)
	}
}

func TestNewRefusesOpenGateway(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "mem")
	_ = memory.Init(repo)
	if _, err := New(Options{MemoryRepo: repo, StateDir: dir}); err == nil {
		t.Fatal("gateway without token or passphrase must be refused")
	}
	if _, err := New(Options{MemoryRepo: repo, StateDir: dir, Token: "short"}); err == nil {
		t.Fatal("short token must be refused")
	}
	if _, err := New(Options{MemoryRepo: repo, StateDir: dir, OwnerPassphrase: testPass, PublicURL: "http://x"}); err == nil {
		t.Fatal("oauth over plain http must be refused")
	}
}

func TestCheckLoopback(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:8420", "localhost:1", "[::1]:2"} {
		if err := CheckLoopback(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:8420", ":8420", "100.64.0.1:8420"} {
		if err := CheckLoopback(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestEnterKeepsFullCoreNowBudget(t *testing.T) {
	f := newFixture(t, "")
	pad := func(n int) string { return strings.Repeat("あ", n/3) }
	if err := os.WriteFile(filepath.Join(f.repo, "AGENTS.md"), []byte(pad(6000)), 0o600); err != nil {
		t.Fatal(err)
	}
	// core+now ≈ 13.9k with a marker deep in now.md (past the old 9000 cut).
	const marker = "DEEP-NOW-MARKER"
	core := "# core\n" + pad(6000)
	now := "# now\n" + pad(7600) + marker + "\n"
	if err := os.WriteFile(filepath.Join(f.repo, "core.md"), []byte(core), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "now.md"), []byte(now), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, err := memory.Context(f.repo, 14000)
	if err != nil || !strings.Contains(ctx, marker) || len(ctx) < 13000 {
		t.Fatalf("fixture: err=%v len=%d marker=%v", err, len(ctx), strings.Contains(ctx, marker))
	}
	if i := strings.Index(ctx, marker); i < 9000 {
		t.Fatalf("marker at %d, want > 9000", i)
	}

	// default over REST
	req, _ := http.NewRequest("GET", f.http.URL+"/api/enter", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := f.http.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out textOut
	err = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if err != nil || !strings.Contains(out.Text, marker) {
		t.Fatalf("default /api/enter lost the marker (err=%v, len=%d)", err, len(out.Text))
	}

	// explicit overall max still clips the whole card
	small, err := EnterText(f.repo, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(small, marker) || len(small) > 5000+len("\n…（以下略）\n") {
		t.Fatalf("explicit max not honoured: len=%d", len(small))
	}
}
