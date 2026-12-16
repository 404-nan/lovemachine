package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/404-nan/lovemachine/internal/memory"
)

// fakeClock は貸し出し期限をちょうどの時刻で試すための時計。
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type routeFixture struct {
	srv   *Server
	http  *httptest.Server
	clk   *fakeClock
	state string
}

// newRouteFixture は本物の handler と jobStore を、固定 bearer と偽の時計で立てる。
func newRouteFixture(t *testing.T) *routeFixture {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "mem")
	if err := memory.Init(repo); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Now().Truncate(time.Second)}
	state := filepath.Join(dir, "state")
	srv, err := New(Options{MemoryRepo: repo, StateDir: state, Token: testToken, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); _ = srv.Close() })
	return &routeFixture{srv: srv, http: ts, clk: clk, state: state}
}

func (f *routeFixture) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, f.http.URL+"/api"+path, rd)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func (f *routeFixture) post(t *testing.T, path string, body any) (int, map[string]any, string) {
	t.Helper()
	code, raw := f.do(t, http.MethodPost, path, body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return code, m, string(raw)
}

type m = map[string]any

func hermes(extra m) m {
	out := m{"assignee": "hermes", "hermes_patrol": true}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func (f *routeFixture) submit(t *testing.T, body m) string {
	t.Helper()
	body["request"] = "do the thing " + randomToken(4)
	code, out, raw := f.post(t, "/dev", body)
	if code != 200 {
		t.Fatalf("submit %v: %d %s", body, code, raw)
	}
	return out["job"].(m)["id"].(string)
}

// take は work/next を呼び、(job id, lease_token, 生の本文) を返す。空 id は票なし。
func (f *routeFixture) take(t *testing.T, body m) (id, lease, raw string) {
	t.Helper()
	code, out, raw := f.post(t, "/work/next", body)
	if code != 200 {
		t.Fatalf("take %v: %d %s", body, code, raw)
	}
	if j, ok := out["job"].(m); ok {
		id = j["id"].(string)
	}
	lease, _ = out["lease_token"].(string)
	return id, lease, raw
}

func (f *routeFixture) done(t *testing.T, id, lease string) (int, string) {
	t.Helper()
	body := m{"id": id, "result": "finished", "worker": "w"}
	if lease != "" {
		body["lease_token"] = lease
	}
	code, _, raw := f.post(t, "/work/done", body)
	return code, raw
}

// readback は同じ ID を /job と一覧から読み、token が出ていないことと状態を確かめる。
func (f *routeFixture) readback(t *testing.T, id, wantStatus string, secrets ...string) {
	t.Helper()
	code, raw := f.do(t, http.MethodGet, "/job?id="+id, nil)
	if code != 200 {
		t.Fatalf("readback %s: %d %s", id, code, raw)
	}
	var out struct{ Job m }
	_ = json.Unmarshal(raw, &out)
	if out.Job["id"] != id || out.Job["status"] != wantStatus {
		t.Fatalf("readback %s = %s, want status %s", id, raw, wantStatus)
	}
	_, list := f.do(t, http.MethodGet, "/job", nil)
	for _, body := range [][]byte{raw, list} {
		if bytes.Contains(body, []byte("lease_token")) || bytes.Contains(body, []byte("LeaseToken")) {
			t.Fatalf("lease token field leaked: %s", body)
		}
		for _, s := range secrets {
			if s != "" && bytes.Contains(body, []byte(s)) {
				t.Fatalf("lease token value leaked: %s", body)
			}
		}
	}
}

func TestRouteRejectsOtherCombinations(t *testing.T) {
	f := newRouteFixture(t)
	bad := []m{
		{"assignee": ""},
		{"hermes_patrol": false},
		{"assignee": "", "hermes_patrol": false},
		{"assignee": nil},
		{"hermes_patrol": nil},
		{"assignee": nil, "hermes_patrol": nil},
		{"assignee": "hermes"},
		{"hermes_patrol": true},
		{"assignee": "hermes", "hermes_patrol": false},
		{"assignee": "Hermes", "hermes_patrol": true},
		{"assignee": " hermes", "hermes_patrol": true},
		{"assignee": "hermes ", "hermes_patrol": true},
		{"assignee": "other", "hermes_patrol": true},
		{"assignee": "other"},
		{"assignee": " "},
		{"assignee": "", "hermes_patrol": true},
	}
	for _, b := range bad {
		sub := m{"request": "valid request text"}
		for k, v := range b {
			sub[k] = v
		}
		if code, _, raw := f.post(t, "/dev", sub); code != http.StatusBadRequest {
			t.Errorf("/dev %v accepted: %d %s", b, code, raw)
		}
		if code, _, raw := f.post(t, "/work/next", b); code != http.StatusBadRequest {
			t.Errorf("/work/next %v accepted: %d %s", b, code, raw)
		}
	}
	// 絞った取り手は think を取れない
	if code, _, _ := f.post(t, "/work/next", hermes(m{"kind": "think"})); code != http.StatusBadRequest {
		t.Error("routed think take must be refused")
	}
	if code, _, _ := f.post(t, "/work/next", hermes(m{"kind": "bogus"})); code != http.StatusBadRequest {
		t.Error("bad kind must be refused")
	}
	// 断った依頼は何も積んでいない
	_, raw := f.do(t, http.MethodGet, "/job", nil)
	if strings.Contains(string(raw), `"id"`) {
		t.Fatalf("rejected submissions must not queue anything: %s", raw)
	}
}

func TestRouteBadSelectorDoesNotTakeGenericJob(t *testing.T) {
	f := newRouteFixture(t)
	id := f.submit(t, m{})
	for _, bad := range []m{{"hermes_patrol": false}, {"assignee": ""}, {"assignee": nil}, {"hermes_patrol": nil}} {
		if code, _, raw := f.post(t, "/work/next", bad); code != http.StatusBadRequest {
			t.Errorf("take %v = %d %s, want 400", bad, code, raw)
		}
		f.readback(t, id, "queued")
	}
	if got, _, _ := f.take(t, m{}); got != id {
		t.Fatalf("ordinary take = %s, want %s", got, id)
	}
}

func TestRouteFenceBothWays(t *testing.T) {
	f := newRouteFixture(t)
	gen := f.submit(t, m{})
	f.clk.Advance(time.Second)
	rt := f.submit(t, hermes(nil))

	// 通常の取り手は絞った票を取らない（絞った票のほうが新しいが、古い通常票だけを取る）
	if id, lease, raw := f.take(t, m{"worker": "g1"}); id != gen || lease != "" || strings.Contains(raw, "lease_token") {
		t.Fatalf("generic take = %s lease=%q %s", id, lease, raw)
	}
	if id, _, _ := f.take(t, m{"worker": "g2"}); id != "" {
		t.Fatalf("generic worker claimed a routed job: %s", id)
	}
	// 絞った取り手は通常票を取らない
	if id, lease, _ := f.take(t, hermes(m{"worker": "h1"})); id != rt || lease == "" {
		t.Fatalf("routed take = %s lease=%q", id, lease)
	}
	if id, _, _ := f.take(t, hermes(m{"worker": "h2"})); id != "" {
		t.Fatalf("routed worker claimed something extra: %s", id)
	}

	// 通常票しか無いとき、絞った取り手は何も取れない
	f2 := newRouteFixture(t)
	f2.submit(t, m{})
	if id, _, _ := f2.take(t, hermes(nil)); id != "" {
		t.Fatalf("routed selector claimed a generic job: %s", id)
	}
	// 絞った票しか無いとき、通常の取り手は何も取れない（think でも）
	f3 := newRouteFixture(t)
	f3.submit(t, hermes(nil))
	for _, kind := range []string{"", "dev", "think"} {
		if id, _, _ := f3.take(t, m{"kind": kind}); id != "" {
			t.Fatalf("generic %q selector claimed a routed job: %s", kind, id)
		}
	}
	// 通常票の古い貸し出しを取り直す道でも、絞った票には届かない
	f3.clk.Advance(takenStale + time.Hour)
	if id, _, _ := f3.take(t, m{}); id != "" {
		t.Fatalf("generic stale reclaim reached a routed job: %s", id)
	}
}

func TestRouteFenceMismatchedRecordClaimableByNobody(t *testing.T) {
	f := newRouteFixture(t)
	for _, odd := range []Job{
		{Assignee: "hermes"}, {HermesPatrol: true}, {Assignee: "other", HermesPatrol: true},
	} {
		j, err := f.srv.jobs.newJob("dev", "x", "odd", "odd job text")
		if err != nil {
			t.Fatal(err)
		}
		j.Assignee, j.HermesPatrol = odd.Assignee, odd.HermesPatrol
		f.srv.jobs.mu.Lock()
		err = f.srv.jobs.saveLocked(j)
		f.srv.jobs.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	if id, _, _ := f.take(t, m{}); id != "" {
		t.Fatalf("generic took a half-routed record: %s", id)
	}
	if id, _, _ := f.take(t, hermes(nil)); id != "" {
		t.Fatalf("routed took a half-routed record: %s", id)
	}
}

func TestRouteSimultaneousClaim(t *testing.T) {
	f := newRouteFixture(t)
	rt := f.submit(t, hermes(nil))
	gen := f.submit(t, m{})

	const n = 24
	type res struct {
		routed bool
		id     string
		lease  string
	}
	out := make(chan res, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			body := m{"worker": "w" + string(rune('a'+i))}
			routed := i%2 == 0
			if routed {
				body = hermes(body)
			}
			id, lease, _ := f.take(t, body)
			out <- res{routed, id, lease}
		}(i)
	}
	close(start)
	wg.Wait()
	close(out)
	got := map[string]int{}
	var routedLease string
	for r := range out {
		if r.id == "" {
			continue
		}
		got[r.id]++
		if r.routed && r.id != rt || !r.routed && r.id != gen {
			t.Fatalf("cross-claim: routed=%v took %s", r.routed, r.id)
		}
		if r.routed {
			routedLease = r.lease
		} else if r.lease != "" {
			t.Fatalf("generic take got a lease token")
		}
	}
	if got[rt] != 1 || got[gen] != 1 || len(got) != 2 || routedLease == "" {
		t.Fatalf("each job must be claimed exactly once: %v", got)
	}
}

func TestRouteLeaseTokenRequiredAndRedacted(t *testing.T) {
	f := newRouteFixture(t)
	id := f.submit(t, hermes(nil))
	f.readback(t, id, "queued")

	got, lease, raw := f.take(t, hermes(m{"worker": "w"}))
	if got != id || len(lease) < 32 {
		t.Fatalf("take = %s lease=%q", got, lease)
	}
	if strings.Count(raw, lease) != 1 {
		t.Fatalf("take should return the token exactly once: %s", raw)
	}
	f.readback(t, id, "taken", lease)

	if code, _ := f.done(t, id, ""); code != http.StatusBadRequest {
		t.Fatal("completion without token accepted")
	}
	if code, body := f.done(t, id, "wrong"+lease); code != http.StatusBadRequest || strings.Contains(body, lease) {
		t.Fatalf("wrong token accepted or echoed: %d %s", code, body)
	}
	f.readback(t, id, "taken", lease)

	code, body := f.done(t, id, lease)
	if code != 200 || strings.Contains(body, lease) || strings.Contains(body, "lease_token") {
		t.Fatalf("done = %d %s", code, body)
	}
	f.readback(t, id, "done", lease)
	// 閉じた票は二度閉じられない（同じ token でも）
	if code, _ := f.done(t, id, lease); code != http.StatusBadRequest {
		t.Fatal("double completion accepted")
	}
	// token は閉じたあと保存からも消える
	if raw, _ := os.ReadFile(f.srv.jobs.path(id)); bytes.Contains(raw, []byte(lease)) {
		t.Fatal("lease token left on disk after completion")
	}
}

func TestRouteLeaseExpiryExactBoundary(t *testing.T) {
	f := newRouteFixture(t)
	id := f.submit(t, hermes(nil))
	_, lease, _ := f.take(t, hermes(m{"worker": "w"}))

	f.clk.Advance(takenStale - time.Nanosecond)
	// 期限の直前はまだ有効。ただし試すと閉じてしまうので、まず取り直せないことだけ見る
	if other, _, _ := f.take(t, hermes(m{"worker": "w2"})); other != "" {
		t.Fatalf("live lease was reclaimed: %s", other)
	}
	f.clk.Advance(time.Nanosecond) // ちょうど 6 時間
	if code, body := f.done(t, id, lease); code != http.StatusBadRequest || !strings.Contains(body, "expired") {
		t.Fatalf("completion at exact expiry accepted: %d %s", code, body)
	}
	f.readback(t, id, "taken", lease)

	// 直前なら通る（別の票で確かめる）
	f2 := newRouteFixture(t)
	id2 := f2.submit(t, hermes(nil))
	_, lease2, _ := f2.take(t, hermes(m{"worker": "w"}))
	f2.clk.Advance(takenStale - time.Nanosecond)
	if code, body := f2.done(t, id2, lease2); code != 200 {
		t.Fatalf("completion just before expiry refused: %d %s", code, body)
	}
}

func TestRouteABAOldTokenAfterReclaimBySameWorker(t *testing.T) {
	f := newRouteFixture(t)
	id := f.submit(t, hermes(nil))
	_, old, _ := f.take(t, hermes(m{"worker": "same"}))

	f.clk.Advance(takenStale) // ちょうど期限で取り直せる
	again, fresh, _ := f.take(t, hermes(m{"worker": "same"}))
	if again != id || fresh == "" || fresh == old {
		t.Fatalf("reclaim = %s old=%q fresh=%q", again, old, fresh)
	}
	// 同じ worker 名でも古い token では閉じられない
	body := m{"id": id, "worker": "same", "result": "late", "lease_token": old}
	if code, _, raw := f.post(t, "/work/done", body); code != http.StatusBadRequest || strings.Contains(raw, fresh) {
		t.Fatalf("old token accepted after reclaim: %d %s", code, raw)
	}
	f.readback(t, id, "taken", old, fresh)
	body["lease_token"] = fresh
	if code, _, raw := f.post(t, "/work/done", body); code != 200 {
		t.Fatalf("fresh token refused: %s", raw)
	}
	f.readback(t, id, "done", old, fresh)
}

func TestRouteSimultaneousCompletion(t *testing.T) {
	f := newRouteFixture(t)
	id := f.submit(t, hermes(nil))
	_, lease, _ := f.take(t, hermes(m{"worker": "w"}))
	const n = 12
	var ok int
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if code, _ := f.done(t, id, lease); code == 200 {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d completions succeeded, want exactly 1", ok)
	}
}

func TestLegacyJobsUnchanged(t *testing.T) {
	f := newRouteFixture(t)
	id := f.submit(t, m{})
	got, lease, raw := f.take(t, m{"worker": "w"})
	if got != id || lease != "" || strings.Contains(raw, "lease_token") || strings.Contains(raw, "assignee") {
		t.Fatalf("legacy take = %s", raw)
	}
	// 従来の期限は「6時間を超えたら」。ちょうどでは取り直せず、完了も通る
	f.clk.Advance(takenStale)
	if other, _, _ := f.take(t, m{"worker": "x"}); other != "" {
		t.Fatalf("legacy lease reclaimed at exactly 6h: %s", other)
	}
	if code, body := f.done(t, id, ""); code != 200 {
		t.Fatalf("legacy completion without token refused: %d %s", code, body)
	}
	// 渡された token は通常票では無視される
	id2 := f.submit(t, m{})
	f.take(t, m{"worker": "w"})
	if code, body := f.done(t, id2, "unused"); code != 200 {
		t.Fatalf("legacy completion with stray token refused: %d %s", code, body)
	}
	f.readback(t, id2, "done")
	// 通常票の取り直しは従来どおり（6時間超）
	id3 := f.submit(t, m{})
	f.take(t, m{"worker": "a"})
	f.clk.Advance(takenStale + time.Second)
	if again, _, _ := f.take(t, m{"worker": "b"}); again != id3 {
		t.Fatalf("legacy stale reclaim broke: %s", again)
	}
	// think は通常どおり
	if code, _, raw := f.post(t, "/think", m{"question": "なぜ"}); code != 200 {
		t.Fatalf("think: %s", raw)
	}
	if tid, _, _ := f.take(t, m{"kind": "think"}); tid == "" {
		t.Fatal("generic think take broke")
	}
}

func TestRouteLeaseSurvivesRestart(t *testing.T) {
	f := newRouteFixture(t)
	id := f.submit(t, hermes(nil))
	_, lease, _ := f.take(t, hermes(m{"worker": "w"}))
	// 同じ state を別の store で開き直しても、同じ token だけが通る
	s2, err := newJobStore(f.state, "", f.clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Finish(id, "token/w", "r", false, "nope"); err == nil {
		t.Fatal("wrong token accepted after reopen")
	}
	j, err := s2.Finish(id, "token/w", "r", false, lease)
	if err != nil || j.Status != "done" {
		t.Fatalf("finish after reopen: %v %v", j, err)
	}
	if b, _ := json.Marshal(j); bytes.Contains(b, []byte(lease)) {
		t.Fatal("token marshalled from a Job")
	}
}

func TestRouteMCPInputSchemaExcludesNull(t *testing.T) {
	f := newFixture(t, "")
	cs := f.session(t, testToken)
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, tool := range tools.Tools {
		if tool.Name != "love_dev" && tool.Name != "love_work_next" {
			continue
		}
		found++
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct{ Type any } `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		for field, want := range map[string]string{"assignee": "string", "hermes_patrol": "boolean"} {
			if got := schema.Properties[field].Type; got != want {
				t.Errorf("%s %s type = %v, want %s", tool.Name, field, got, want)
			}
		}
	}
	if found != 2 {
		t.Fatalf("found %d routing tools, want 2", found)
	}
}

func TestRouteViaMCPTools(t *testing.T) {
	f := newFixture(t, "")
	cs := f.session(t, testToken)

	for _, args := range []m{{"hermes_patrol": false}, {"assignee": ""}, {"assignee": nil}, {"hermes_patrol": nil}} {
		if _, isErr := call(t, cs, "love_work_next", args); !isErr {
			t.Errorf("love_work_next accepted %v", args)
		}
		args["request"] = "patrol the repo"
		if _, isErr := call(t, cs, "love_dev", args); !isErr {
			t.Errorf("love_dev accepted %v", args)
		}
	}

	out, isErr := call(t, cs, "love_dev", map[string]any{"request": "patrol the repo", "assignee": "hermes"})
	if !isErr {
		t.Fatalf("assignee without hermes_patrol accepted: %v", out)
	}
	out, isErr = call(t, cs, "love_dev", map[string]any{"request": "patrol the repo", "assignee": "hermes", "hermes_patrol": true})
	if isErr || out["job"].(map[string]any)["assignee"] != "hermes" {
		t.Fatalf("routed submit = %v", out)
	}
	id := out["job"].(map[string]any)["id"].(string)
	if out, _ := call(t, cs, "love_work_next", nil); out["job"] != nil {
		t.Fatalf("generic MCP take claimed a routed job: %v", out)
	}
	if _, isErr := call(t, cs, "love_work_next", map[string]any{"hermes_patrol": true}); !isErr {
		t.Fatal("hermes_patrol alone accepted")
	}
	out, isErr = call(t, cs, "love_work_next", map[string]any{"worker": "h", "assignee": "hermes", "hermes_patrol": true})
	lease, _ := out["lease_token"].(string)
	if isErr || out["job"].(map[string]any)["id"] != id || lease == "" {
		t.Fatalf("routed take = %v", out)
	}
	for _, args := range []map[string]any{{"id": id}, {}} {
		o, _ := call(t, cs, "love_job", args)
		if b, _ := json.Marshal(o); bytes.Contains(b, []byte(lease)) || bytes.Contains(b, []byte("lease_token")) {
			t.Fatalf("love_job leaked token: %s", b)
		}
	}
	if _, isErr := call(t, cs, "love_work_done", map[string]any{"id": id, "worker": "h", "result": "ok"}); !isErr {
		t.Fatal("MCP completion without token accepted")
	}
	out, isErr = call(t, cs, "love_work_done", map[string]any{"id": id, "worker": "h", "result": "ok", "lease_token": lease})
	if b, _ := json.Marshal(out); isErr || bytes.Contains(b, []byte(lease)) || out["job"].(map[string]any)["status"] != "done" {
		t.Fatalf("MCP done = %s", b)
	}
}
