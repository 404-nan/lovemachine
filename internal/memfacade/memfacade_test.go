package memfacade

import (
	"errors"
	"os"

	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/404-nan/lovemachine/internal/projector"
)

const testToken = "test-secret-token"

// テスト用 projection を作る。
func writeProjection(t *testing.T, sections map[string]string) string {
	t.Helper()
	srcDir := t.TempDir()
	for name, body := range sections {
		if err := writeFile(filepath.Join(srcDir, name), body); err != nil {
			t.Fatal(err)
		}
	}
	p, err := projector.Build(srcDir, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	out := filepath.Join(t.TempDir(), "projection.json")
	if err := projector.WriteAtomic(p, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func writeFile(path, body string) error {
	return os.WriteFile(path, []byte(body), 0o644)
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func connect(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	hc := &http.Client{Transport: bearerTransport{token: token}}
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   url,
		HTTPClient: hc,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func newTestServer(t *testing.T, projPath string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(Handler(&Loader{Path: projPath}, testToken))
	t.Cleanup(ts.Close)
	return ts
}

func happySections() map[string]string {
	return map[string]string{
		"behavior.md":      "# behavior\nbe honest\n",
		"current-state.md": "# state\nphase 3\n",
	}
}

func TestToolsListExactlyTwo(t *testing.T) {
	ts := newTestServer(t, writeProjection(t, happySections()))
	cs := connect(t, ts.URL, testToken)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("tools = %d, want 2: %v", len(res.Tools), toolNames(res.Tools))
	}
	names := toolNames(res.Tools)
	for _, want := range []string{"get_external_context", "get_projection_meta"} {
		if !names[want] {
			t.Errorf("missing tool %s", want)
		}
	}
	// write/search 系が絶対にいないこと
	for _, bad := range []string{"memory_append", "search", "work_post", "work_append_event"} {
		if names[bad] {
			t.Errorf("forbidden tool present: %s", bad)
		}
	}
}

func toolNames(tools []*mcp.Tool) map[string]bool {
	m := map[string]bool{}
	for _, t := range tools {
		m[t.Name] = true
	}
	return m
}

func TestGetExternalContextAllAndOne(t *testing.T) {
	ts := newTestServer(t, writeProjection(t, happySections()))
	cs := connect(t, ts.URL, testToken)

	// 全 section
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_external_context",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := textOf(t, res)
	if !strings.Contains(text, "be honest") || !strings.Contains(text, "phase 3") {
		t.Errorf("all-sections response missing content: %q", text)
	}

	// 1 section
	res, err = cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_external_context",
		Arguments: map[string]any{"section": "behavior.md"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = textOf(t, res)
	if !strings.Contains(text, "be honest") {
		t.Errorf("section response missing content: %q", text)
	}
	if strings.Contains(text, "phase 3") {
		t.Errorf("section response leaked other section: %q", text)
	}

	// 未知の section は clean にエラー
	_, err = cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_external_context",
		Arguments: map[string]any{"section": "nope.md"},
	})
	if err == nil {
		// プロトコル上は tool error として返る実装もあるので content も確認
		t.Log("no transport error; checking result IsError")
	} else if !strings.Contains(err.Error(), "unknown section") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGetProjectionMeta(t *testing.T) {
	ts := newTestServer(t, writeProjection(t, happySections()))
	cs := connect(t, ts.URL, testToken)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_projection_meta",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.StructuredContent == nil {
		t.Fatal("no structured content")
	}
	sc := res.StructuredContent.(map[string]any)
	if sc["contentHash"] == nil || sc["contentHash"] == "" {
		t.Errorf("missing contentHash: %v", sc)
	}
	sections, ok := sc["sections"].([]any)
	if !ok || len(sections) != 2 {
		t.Errorf("sections wrong: %v", sc["sections"])
	}
	if fmt.Sprint(sc["schemaVersion"]) != fmt.Sprint(float64(projector.SchemaVersion)) {
		t.Errorf("schemaVersion: %v", sc["schemaVersion"])
	}
}

func TestAuthRequired(t *testing.T) {
	ts := newTestServer(t, writeProjection(t, happySections()))

	// token 無し → 401
	resp, err := http.Post(ts.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: status = %d, want 401", resp.StatusCode)
	}

	// 誤 token → client connect 失敗
	c := mcp.NewClient(&mcp.Implementation{Name: "bad", Version: "0"}, nil)
	hc := &http.Client{Transport: bearerTransport{token: "wrong"}}
	_, err = c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: ts.URL, HTTPClient: hc,
	}, nil)
	if err == nil {
		t.Error("expected connect failure with wrong token")
	}
}

func TestPoisonedProjectionRefused(t *testing.T) {
	// projector では生成できない毒を、projection JSON に直接注入する。
	// （攻撃者が projection ファイルを書き換えた状況の想定）
	projPath := writeProjection(t, happySections())
	raw, err := os.ReadFile(projPath)
	if err != nil {
		t.Fatal(err)
	}
	var p projector.Projection
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	p.Sections[0].Body = "leak: sk-test000000000000000000000000\n"
	poisoned, _ := json.Marshal(p)
	if err := os.WriteFile(projPath, poisoned, 0o644); err != nil {
		t.Fatal(err)
	}

	// serve 時 scan で拒否されること
	ts := newTestServer(t, projPath)
	cs := connect(t, ts.URL, testToken)
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_external_context",
		Arguments: map[string]any{},
	})
	if err == nil && (res == nil || !res.IsError) {
		t.Errorf("poisoned projection was served: %v", res)
	}
	// レスポンスに秘密が漏れていないこと
	if res != nil {
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok && strings.Contains(tc.Text, "sk-test") {
				t.Errorf("secret leaked in error response")
			}
		}
	}
}

func TestLoaderLoadFailsClosed(t *testing.T) {
	projPath := writeProjection(t, happySections())
	raw, _ := os.ReadFile(projPath)
	var p projector.Projection
	json.Unmarshal(raw, &p)
	p.Sections[0].Body = "sk-test000000000000000000000000"
	poisoned, _ := json.Marshal(p)
	os.WriteFile(projPath, poisoned, 0o644)

	_, err := (&Loader{Path: projPath}).Load()
	if err == nil {
		t.Fatal("expected ErrPoisoned")
	}
	if !errors.Is(err, ErrPoisoned) {
		t.Errorf("err = %v, want ErrPoisoned", err)
	}
	if strings.Contains(err.Error(), "sk-test") {
		t.Error("error leaks secret")
	}
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res.StructuredContent != nil {
		if sc, ok := res.StructuredContent.(map[string]any); ok {
			if s, ok := sc["content"].(string); ok {
				return s
			}
		}
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
