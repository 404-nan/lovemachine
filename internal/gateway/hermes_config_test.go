package gateway

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/404-nan/lovemachine/internal/memory"
)

const fakeHermesValue = "FAKE-hermes-worker-key-not-a-secret-000000"

func hermesConfig(t *testing.T, listen, hermes string) string {
	t.Helper()
	body := `{"state_dir": "` + filepath.Join(t.TempDir(), "state") + `", "gateway": {"listen": "` + listen + `", "hermes_token": "` + hermes + `"}}`
	p := filepath.Join(t.TempDir(), "love.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// gateway.hermes_token の env 参照は gateway serve の起動側だけが検証・解決する。
func TestResolveHermesTokenEnvReferenceOnly(t *testing.T) {
	t.Setenv("LOVE_TEST_HERMES", fakeHermesValue)
	if v, err := resolveHermesToken("env:LOVE_TEST_HERMES"); err != nil || v != fakeHermesValue {
		t.Fatalf("env reference: %v %q", err, v)
	}
	if v, err := resolveHermesToken(""); err != nil || v != "" {
		t.Fatalf("omitted: %v %q", err, v)
	}
	t.Setenv("LOVE_TEST_HERMES_EMPTY", "")
	t.Setenv("LOVE_TEST_HERMES_BLANK", " \n")
	os.Unsetenv("LOVE_TEST_HERMES_UNSET")
	for _, bad := range []string{
		fakeHermesValue, "env:", " env:LOVE_TEST_HERMES", "env: LOVE_TEST_HERMES", "env:LOVE_TEST_HERMES ",
		"env:LOVE_TEST_HERMES_EMPTY", "env:LOVE_TEST_HERMES_BLANK", "env:LOVE_TEST_HERMES_UNSET",
	} {
		v, err := resolveHermesToken(bad)
		if err == nil || v != "" {
			t.Errorf("hermes_token %q accepted (%q)", bad, v)
		} else if strings.Contains(err.Error(), "not-a-secret") {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}

// 起動経路でも拒否される。拒否は loopback や State の検査より前で、鍵の値は出さない。
func TestServeRefusesBadHermesTokenReference(t *testing.T) {
	t.Setenv("LOVE_TEST_HERMES_EMPTY", "")
	os.Unsetenv("LOVE_TEST_HERMES_UNSET")
	t.Setenv("LOVE_TEST_HERMES", fakeHermesValue)
	for name, ref := range map[string]string{
		"literal": fakeHermesValue, "bare prefix": "env:", "empty": "env:LOVE_TEST_HERMES_EMPTY", "unset": "env:LOVE_TEST_HERMES_UNSET",
	} {
		var stderr bytes.Buffer
		if code := runServe([]string{"--config", hermesConfig(t, "127.0.0.1:0", ref)}, &stderr); code != 1 {
			t.Errorf("%s: exit %d, want 1", name, code)
		}
		if !strings.Contains(stderr.String(), "gateway.hermes_token") || strings.Contains(stderr.String(), "not-a-secret") {
			t.Errorf("%s: stderr = %q", name, stderr.String())
		}
	}
	// 正しい参照は解決を通り抜け、次の検査（非 loopback の listen）で止まる。サーバーは立てない。
	var stderr bytes.Buffer
	if code := runServe([]string{"--config", hermesConfig(t, "0.0.0.0:1", "env:LOVE_TEST_HERMES")}, &stderr); code != 1 || strings.Contains(stderr.String(), "hermes_token") {
		t.Errorf("valid reference: exit %d, stderr %q", code, stderr.String())
	}
}

func newWithHermes(t *testing.T, o Options) (*Server, error) {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "mem")
	if err := memory.Init(repo); err != nil {
		t.Fatal(err)
	}
	o.MemoryRepo, o.StateDir = repo, filepath.Join(dir, "state")
	return New(o)
}

func hermesTakeStatus(t *testing.T, srv *Server, key string) int {
	t.Helper()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/work/next", strings.NewReader(`{"assignee":"hermes","hermes_patrol":true}`))
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// 環境変数やファイル由来の鍵は末尾に改行が付きやすい。bearer の解析（strings.Fields）は空白を落とすので、
// 生のまま比べると起動はできても常に 401 になる。前後の空白は落として使い、空白を除いた鍵で認証できる。
func TestHermesKeyWithSurroundingWhitespaceAuthenticates(t *testing.T) {
	for _, pad := range []struct{ pre, post string }{{"", "\n"}, {"", " "}, {"", "\r\n"}, {"\t", "\n"}, {" ", " "}} {
		srv, err := newWithHermes(t, Options{Token: testToken, HermesToken: pad.pre + testHermesToken + pad.post})
		if err != nil {
			t.Fatalf("%q: %v", pad.pre+pad.post, err)
		}
		if got := hermesTakeStatus(t, srv, testHermesToken); got != http.StatusOK {
			t.Errorf("padding %q: dedicated key = %d, want 200", pad.pre+pad.post, got)
		}
		if got := hermesTakeStatus(t, srv, testHermesToken+"x"); got != http.StatusUnauthorized {
			t.Errorf("padding %q: wrong key = %d, want 401", pad.pre+pad.post, got)
		}
		// 共有 token の比較は変わらない（空白を足した鍵を専用の鍵に化けさせない）。
		if got := hermesTakeStatus(t, srv, testToken); got != http.StatusForbidden {
			t.Errorf("padding %q: shared token on a routed take = %d, want 403", pad.pre+pad.post, got)
		}
		_ = srv.Close()
	}
}

// 空白を落としてから、空・短さ・内側の空白・共有鍵や合言葉との重複を判定する。拒否の文面に鍵は出さない。
func TestHermesKeyRefusedAfterTrimming(t *testing.T) {
	fake := testHermesToken
	cases := map[string]Options{
		"only whitespace":                 {Token: testToken, HermesToken: " \n\t"},
		"31 characters plus a newline":    {Token: testToken, HermesToken: fake[:31] + "\n"},
		"space inside the key":            {Token: testToken, HermesToken: fake[:20] + " " + fake[20:]},
		"newline inside the key":          {Token: testToken, HermesToken: fake[:20] + "\n" + fake[20:]},
		"shared token plus a newline":     {Token: fake, HermesToken: fake + "\n"},
		"padded shared token":             {Token: fake + "\n", HermesToken: fake},
		"passphrase surrounded by spaces": {Token: testToken, OwnerPassphrase: fake, PublicURL: "https://x.example", HermesToken: " " + fake + " "},
		"padded passphrase":               {Token: testToken, OwnerPassphrase: fake + " ", PublicURL: "https://x.example", HermesToken: fake},
	}
	for name, o := range cases {
		srv, err := newWithHermes(t, o)
		if err == nil {
			_ = srv.Close()
			t.Errorf("%s accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "not-a-secret") {
			t.Errorf("%s: error echoes the key: %v", name, err)
		}
	}
}
