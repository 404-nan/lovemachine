package servecmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func memorySearchSession(t *testing.T, repo string) *mcp.ClientSession {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	AddLocalTools(server, repo, t.TempDir(), true)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

type hit struct {
	File  string `json:"file"`
	Line  int    `json:"line"`
	Text  string `json:"text"`
	Match string `json:"match"`
}

func searchTool(t *testing.T, cs *mcp.ClientSession, args map[string]any) []hit {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "memory_search", Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("memory_search %v: err=%v res=%+v", args, err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var out struct {
		Hits []hit `json:"hits"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out.Hits
}

// The memory_search tool keeps its input (query, limit, repo) and output
// (hits[].file/line/text) and adds only optional fields.
func TestMemorySearchToolCompatible(t *testing.T) {
	repo := t.TempDir()
	for rel, body := range map[string]string{
		"core.md":       "# core\n",
		"now.md":        "# now\n- 2026-12-02: LoveMachine migration\n",
		"topics/ops.md": "# ops\n- サーバの再起動は日曜\n",
	} {
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cs := memorySearchSession(t, repo)

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range tools.Tools {
		if tl.Name != "memory_search" {
			continue
		}
		schema, _ := json.Marshal(tl.InputSchema)
		for _, want := range []string{`"query"`, `"limit"`, `"repo"`, `"exact"`, `"required":["query"]`} {
			if !strings.Contains(string(schema), want) {
				t.Fatalf("input schema missing %s: %s", want, schema)
			}
		}
	}

	hits := searchTool(t, cs, map[string]any{"query": "lovemachine migration"})
	if len(hits) != 1 || hits[0].File != "now.md" || hits[0].Line != 2 || hits[0].Text != "- 2026-12-02: LoveMachine migration" {
		t.Fatalf("hits=%+v", hits)
	}
	hits = searchTool(t, cs, map[string]any{"query": "サーバー 再起動", "limit": 5})
	if len(hits) != 1 || hits[0].File != "topics/ops.md" || hits[0].Match != "exact" {
		t.Fatalf("folded hits=%+v", hits)
	}
	if hits = searchTool(t, cs, map[string]any{"query": "サーバー 再起動", "exact": true}); len(hits) != 0 {
		t.Fatalf("exact mode should be the plain substring search: %+v", hits)
	}
	// Close-but-not-matching lines only when asked for (fuzzy: true).
	if hits = searchTool(t, cs, map[string]any{"query": "再起動の段取り"}); len(hits) != 0 {
		t.Fatalf("default must not return fuzzy lines: %+v", hits)
	}
	if hits = searchTool(t, cs, map[string]any{"query": "再起動の段取り", "fuzzy": true}); len(hits) != 1 || hits[0].Match != "fuzzy" {
		t.Fatalf("fuzzy opt-in: %+v", hits)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "memory_search", Arguments: map[string]any{"query": "x", "repo": "/elsewhere"}})
	if err != nil || !res.IsError {
		t.Fatalf("repo override must stay refused on a locked server: %+v %v", res, err)
	}
}
