package servecmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/404-nan/lovemachine/internal/memory"
)

func connectLocalTools(t *testing.T, repo string) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test-local", Version: "0"}, nil)
	AddLocalTools(server, repo, t.TempDir(), false)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(ts.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callLocalTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("%s tool error: %+v", name, res.Content)
	}
	out, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("%s structured content type=%T", name, res.StructuredContent)
	}
	return out
}

func TestGen3MemoryToolsAreRegisteredAndWork(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	t.Setenv("LOVEMACHINE_STATE_DIR", t.TempDir())
	t.Setenv("LOVE_EMBED_CMD", "")
	t.Setenv("LOVE_EMBED_MODEL", "")
	if err := memory.Init(repo); err != nil {
		t.Fatal(err)
	}
	cs := connectLocalTools(t, repo)
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, tool := range tools.Tools {
		seen[tool.Name] = true
	}
	for _, name := range []string{"memory_remember", "memory_supersede", "memory_related"} {
		if !seen[name] {
			t.Fatalf("tool %s missing", name)
		}
	}

	remembered := callLocalTool(t, cs, "memory_remember", map[string]any{
		"file": "topics/decisions.md", "text": "Atlas relay color is red", "source": "test", "confidence": "high",
	})
	if remembered["action"] != "add" {
		t.Fatalf("remembered=%v", remembered)
	}
	raw, err := os.ReadFile(filepath.Join(repo, "topics/decisions.md"))
	if err != nil {
		t.Fatal(err)
	}
	lineNo := 0
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "Atlas relay color is red") {
			lineNo = i + 1
		}
	}
	if lineNo == 0 {
		t.Fatal("remembered line not found")
	}
	superseded := callLocalTool(t, cs, "memory_supersede", map[string]any{
		"refs": []any{map[string]any{"file": "topics/decisions.md", "line": lineNo, "expect": "Atlas relay color is red"}},
		"by":   "topics/decisions.md:99",
	})
	changed, ok := superseded["changed"].([]any)
	if !ok || len(changed) != 1 || !strings.Contains(changed[0].(string), "[superseded ") {
		t.Fatalf("superseded=%v", superseded)
	}
	related := callLocalTool(t, cs, "memory_related", map[string]any{"name": "Atlas"})
	lines, ok := related["lines"].([]any)
	if !ok || len(lines) != 1 {
		t.Fatalf("related=%v", related)
	}
	first := lines[0].(map[string]any)
	if first["retired"] != true {
		t.Fatalf("related line is not retired: %v", first)
	}
}
