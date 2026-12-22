// /mcp の Host 検査の試験。許した Host（public_url と gateway.allowed_hosts）だけが通り、
// それ以外は 403、bearer 無しは Host に関係なく 401 のままであることを確かめる。
package gateway

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/404-nan/lovemachine/internal/memory"
)

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`

// newHostServer は loopback で待つ gateway を立てる（前段の tunnel や socat と同じ形）。
func newHostServer(t *testing.T, publicURL string, allowed []string) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "mem")
	if err := memory.Init(repo); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Options{PublicURL: publicURL, AllowedHosts: allowed, MemoryRepo: repo, StateDir: filepath.Join(dir, "state"), Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { hs.Close(); _ = srv.Close() })
	return hs
}

func initializeWithHost(t *testing.T, hs *httptest.Server, host, token string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, hs.URL+"/mcp", strings.NewReader(initializeBody))
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := hs.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestMCPHostAllowList(t *testing.T) {
	hs := newHostServer(t, "https://love-mcp.example", []string{"100.64.0.1:8421", "Box.Tail.ts.net:8421"})
	cases := map[string]struct {
		host  string
		token string
		want  int
	}{
		"public_url host":            {"love-mcp.example", testToken, http.StatusOK},
		"public_url host, any case":  {"LOVE-MCP.example", testToken, http.StatusOK},
		"public_url host with port":  {"love-mcp.example:443", testToken, http.StatusOK},
		"tailnet ip entry":           {"100.64.0.1:8421", testToken, http.StatusOK},
		"tailnet name entry":         {"box.tail.ts.net:8421", testToken, http.StatusOK},
		"localhost still works":      {"", testToken, http.StatusOK},
		"tailnet ip, other port":     {"100.64.0.1:9999", testToken, http.StatusForbidden},
		"tailnet ip, no port":        {"100.64.0.1", testToken, http.StatusForbidden},
		"unlisted host":              {"evil.example", testToken, http.StatusForbidden},
		"suffix of allowed host":     {"x.love-mcp.example", testToken, http.StatusForbidden},
		"no bearer, allowed host":    {"love-mcp.example", "", http.StatusUnauthorized},
		"no bearer, unlisted host":   {"evil.example", "", http.StatusUnauthorized},
		"wrong bearer, allowed host": {"love-mcp.example", "wrong-token-0123456789-abcdefghijkl", http.StatusUnauthorized},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := initializeWithHost(t, hs, c.host, c.token); got != c.want {
				t.Fatalf("Host %q: status = %d, want %d", c.host, got, c.want)
			}
		})
	}
}

// public_url だけを設定した時も、その Host は通る（allowed_hosts は任意）。
func TestMCPHostPublicURLOnly(t *testing.T) {
	hs := newHostServer(t, "https://love-mcp.example", nil)
	if got := initializeWithHost(t, hs, "love-mcp.example", testToken); got != http.StatusOK {
		t.Fatalf("public_url host: status = %d, want 200", got)
	}
	if got := initializeWithHost(t, hs, "evil.example", testToken); got != http.StatusForbidden {
		t.Fatalf("unlisted host: status = %d, want 403", got)
	}
}

// 何も設定しなければ、今までどおり localhost だけ。
func TestMCPHostDefaultLocalhostOnly(t *testing.T) {
	hs := newHostServer(t, "", nil)
	if got := initializeWithHost(t, hs, "", testToken); got != http.StatusOK {
		t.Fatalf("localhost: status = %d, want 200", got)
	}
	for _, h := range []string{"love-mcp.example", "100.64.0.1:8421"} {
		if got := initializeWithHost(t, hs, h, testToken); got != http.StatusForbidden {
			t.Fatalf("Host %q: status = %d, want 403", h, got)
		}
	}
}

func TestAllowedHostsRejectsBadEntries(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "mem")
	if err := memory.Init(repo); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", " ", "https://x.example", "x.example/mcp", "*.example", "a b", "x.example:"} {
		if _, err := New(Options{AllowedHosts: []string{bad}, MemoryRepo: repo, StateDir: filepath.Join(dir, "state"), Token: testToken}); err == nil {
			t.Fatalf("allowed_hosts %q: want error", bad)
		}
	}
}
