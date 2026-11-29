package mcpconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testSpec() ServerSpec {
	return ServerSpec{Name: "lovemachine", Command: "love", Args: []string{"serve", "--db", "/tmp/love.db"}}
}

func TestSyncWritesClaudeCodexGeminiAndDevinConfig(t *testing.T) {
	home := t.TempDir()
	claudePath := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(claudePath, []byte(`{"mcpServers":{"existing":{"command":"keep"}},"other":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte("model = \"test\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	actions, err := Sync(home, testSpec(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 4 {
		t.Fatalf("actions=%v, want 4", actions)
	}

	for _, rel := range []string{".claude.json", ".gemini/settings.json", ".config/devin/mcp_config.json"} {
		raw, err := os.ReadFile(filepath.Join(home, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		var decoded struct {
			MCPServers map[string]struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("%s is invalid JSON: %v", rel, err)
		}
		entry := decoded.MCPServers["lovemachine"]
		if entry.Command != "love" || len(entry.Args) != 3 || entry.Args[0] != "serve" {
			t.Fatalf("%s has bad server entry: %+v", rel, entry)
		}
	}
	raw, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "existing") || !strings.Contains(string(raw), "other") {
		t.Fatalf("claude config did not preserve existing keys: %q", raw)
	}

	codex, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(codex)
	for _, needle := range []string{"model = \"test\"", "BEGIN lovemachine managed MCP servers", "[mcp_servers.lovemachine]", "command = \"love\"", "\"serve\""} {
		if !strings.Contains(text, needle) {
			t.Fatalf("codex config missing %q: %q", needle, text)
		}
	}
}

func TestSyncReplacesOnlyManagedCodexBlockAndDryRunWritesNothing(t *testing.T) {
	home := t.TempDir()
	codexPath := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o700); err != nil {
		t.Fatal(err)
	}
	old := "before = 1\n\n# BEGIN lovemachine managed MCP servers\nold = true\n# END lovemachine managed MCP servers\n\nafter = 2\n"
	if err := os.WriteFile(codexPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(home, testSpec(), false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "old = true") || !strings.Contains(text, "before = 1") || !strings.Contains(text, "after = 2") {
		t.Fatalf("managed block replacement damaged config: %q", text)
	}

	home2 := t.TempDir()
	if _, err := Sync(home2, testSpec(), true); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".claude.json", ".codex/config.toml", ".gemini/settings.json", ".config/devin/mcp_config.json"} {
		if _, err := os.Stat(filepath.Join(home2, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("dry-run wrote %s (err=%v)", rel, err)
		}
	}
}
