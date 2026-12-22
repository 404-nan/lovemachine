package mcpconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func countPrefix(actions []string, prefix string) int {
	n := 0
	for _, a := range actions {
		if strings.HasPrefix(a, prefix) {
			n++
		}
	}
	return n
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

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

	actions, err := Sync(home, testSpec(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if wrote := countPrefix(actions, "wrote "); wrote != 4 {
		t.Fatalf("actions=%v, want 4 writes", actions)
	}
	if skipped := countPrefix(actions, "skip "); skipped != 6 {
		t.Fatalf("actions=%v, want 6 not-installed skips", actions)
	}
	if _, err := os.Stat(filepath.Join(home, ".kiro")); !os.IsNotExist(err) {
		t.Fatal("created config for a client that is not installed")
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
	if _, err := Sync(home, testSpec(), Options{}); err != nil {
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
	if err := os.MkdirAll(filepath.Join(home2, ".kiro"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(home2, testSpec(), Options{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".claude.json", ".codex/config.toml", ".gemini/settings.json", ".config/devin/mcp_config.json", ".kiro/settings/mcp.json"} {
		if _, err := os.Stat(filepath.Join(home2, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("dry-run wrote %s (err=%v)", rel, err)
		}
	}
}

func TestSyncKiroKeepsEntryKeysBacksUpAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".kiro", "settings", "mcp.json")
	original := `{"mcpServers":{"other":{"command":"keep"},"lovemachine":{"command":"old","args":["x"],"env":{"A":"1"},"disabled":false,"autoApprove":["memory_search"]}},"big":12345678901234567890,"html":"<a>&"}`
	write(t, path, original)

	actions, err := Sync(home, testSpec(), Options{Only: []string{"kiro"}})
	if err != nil || len(actions) != 1 || !strings.HasPrefix(actions[0], "wrote ") {
		t.Fatalf("actions=%v err=%v", actions, err)
	}
	text := read(t, path)
	for _, want := range []string{`"big": 12345678901234567890`, `"html": "<a>&"`, `"other"`, `"autoApprove"`, `"env"`, `"disabled": false`} {
		if !strings.Contains(text, want) {
			t.Fatalf("kiro config lost %s:\n%s", want, text)
		}
	}
	var decoded struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatal(err)
	}
	if e := decoded.MCPServers["lovemachine"]; e.Command != "love" || strings.Join(e.Args, " ") != "serve --db /tmp/love.db" {
		t.Fatalf("entry=%+v", e)
	}
	if got := read(t, path+".bak-lovemachine"); got != original {
		t.Fatalf("backup=%q", got)
	}

	info, _ := os.Stat(path)
	actions, err = Sync(home, testSpec(), Options{Only: []string{"kiro"}})
	if err != nil || len(actions) != 1 || !strings.HasPrefix(actions[0], "unchanged ") {
		t.Fatalf("second sync actions=%v err=%v", actions, err)
	}
	if after, _ := os.Stat(path); !after.ModTime().Equal(info.ModTime()) || read(t, path) != text {
		t.Fatal("unchanged config was rewritten")
	}
}

func TestSyncOpenCodeLayouts(t *testing.T) {
	// New file: mcp.servers.<name>, command as one array.
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(home, testSpec(), Options{}); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Schema string `json:"$schema"`
		MCP    struct {
			Servers map[string]struct {
				Type    string   `json:"type"`
				Command []string `json:"command"`
			} `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(home, ".config", "opencode", "opencode.json"))), &cfg); err != nil {
		t.Fatal(err)
	}
	if e := cfg.MCP.Servers["lovemachine"]; cfg.Schema == "" || e.Type != "local" || strings.Join(e.Command, " ") != "love serve --db /tmp/love.db" {
		t.Fatalf("opencode cfg=%+v", cfg)
	}

	// Older layout (server directly under mcp) is updated in place.
	home = t.TempDir()
	legacy := filepath.Join(home, ".config", "opencode", "opencode.json")
	write(t, legacy, `{"mcp":{"lovemachine":{"type":"local","command":["old"],"enabled":true}},"theme":"x"}`)
	if _, err := Sync(home, testSpec(), Options{Only: []string{"opencode"}}); err != nil {
		t.Fatal(err)
	}
	text := read(t, legacy)
	if strings.Contains(text, `"servers"`) || !strings.Contains(text, `"enabled": true`) || !strings.Contains(text, `"theme": "x"`) || !strings.Contains(text, `"serve"`) {
		t.Fatalf("legacy opencode config:\n%s", text)
	}

	// A .jsonc with comments is never rewritten; plain-JSON .jsonc is.
	home = t.TempDir()
	jsonc := filepath.Join(home, ".config", "opencode", "opencode.jsonc")
	withComment := "{\n  // my settings\n  \"theme\": \"x\",\n}\n"
	write(t, jsonc, withComment)
	actions, err := Sync(home, testSpec(), Options{Only: []string{"opencode"}})
	if !errors.Is(err, ErrNothingSynced) || len(actions) != 1 || !strings.HasPrefix(actions[0], "skip ") || !strings.Contains(actions[0], "opencode mcp add lovemachine --global -- love serve") {
		t.Fatalf("jsonc actions=%v err=%v", actions, err)
	}
	if read(t, jsonc) != withComment {
		t.Fatal("commented jsonc was rewritten")
	}
	write(t, jsonc, `{"theme":"x"}`)
	if _, err := Sync(home, testSpec(), Options{Only: []string{"opencode"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, jsonc), `"lovemachine"`) {
		t.Fatal("plain jsonc not written")
	}
}

func TestSyncOtherJSONClientsWhenInstalled(t *testing.T) {
	home := t.TempDir()
	for _, dir := range []string{".qwen", ".cursor", ".codeium/windsurf", ".aws/amazonq"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(dir)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Sync(home, testSpec(), Options{}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".qwen/settings.json", ".cursor/mcp.json", ".codeium/windsurf/mcp_config.json", ".aws/amazonq/mcp.json"} {
		if !strings.Contains(read(t, filepath.Join(home, filepath.FromSlash(rel))), `"lovemachine"`) {
			t.Errorf("%s not written", rel)
		}
	}
}

func TestSyncContinuesPastBrokenFileAndRefusesConflicts(t *testing.T) {
	home := t.TempDir()
	gemini := filepath.Join(home, ".gemini", "settings.json")
	write(t, gemini, `{not json`)
	codex := filepath.Join(home, ".codex", "config.toml")
	hand := "[mcp_servers.lovemachine]\ncommand = \"mine\"\n"
	write(t, codex, hand)
	devin := filepath.Join(home, ".config", "devin", "mcp_config.json")
	write(t, devin, `{"mcpServers":"oops"}`)
	if err := os.MkdirAll(filepath.Join(home, ".qwen"), 0o700); err != nil {
		t.Fatal(err)
	}

	actions, err := Sync(home, testSpec(), Options{})
	if err == nil || !strings.Contains(err.Error(), "gemini") || !strings.Contains(err.Error(), "devin") {
		t.Fatalf("want gemini and devin errors, got %v", err)
	}
	if read(t, gemini) != `{not json` || read(t, devin) != `{"mcpServers":"oops"}` {
		t.Fatal("broken config was rewritten")
	}
	if read(t, codex) != hand || countPrefix(actions, "skip "+codex) != 1 {
		t.Fatalf("hand-written codex table touched: actions=%v", actions)
	}
	if !strings.Contains(read(t, filepath.Join(home, ".qwen", "settings.json")), "lovemachine") {
		t.Fatal("qwen config not written after an earlier client failed")
	}
	if _, err := Sync(home, testSpec(), Options{Only: []string{"nope"}}); err == nil {
		t.Fatal("unknown client accepted")
	}
}

func openCodeSchema(t *testing.T) *jsonschema.Resolved {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "opencode-mcp.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func validateOpenCode(t *testing.T, rs *jsonschema.Resolved, path string) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(read(t, path)), &v); err != nil {
		t.Fatal(err)
	}
	if err := rs.Validate(v); err != nil {
		t.Fatalf("%s fails the OpenCode schema: %v\n%s", path, err, read(t, path))
	}
}

func TestSyncOpenCodeRemoteToLocalPassesSchema(t *testing.T) {
	rs := openCodeSchema(t)
	cases := map[string]string{
		"servers": `{"mcp":{"servers":{"lovemachine":{"type":"remote","url":"https://example.invalid/mcp","headers":{"X":"1"},"oauth":{"client_id":"c"},"identity":"x","disabled":true,"timeout":{"startup":5000},"codemode":false}}}}`,
		"legacy":  `{"mcp":{"lovemachine":{"type":"remote","url":"https://example.invalid/mcp","headers":{"X":"1"},"oauth":false,"enabled":false,"timeout":3000}}}`,
	}
	for name, before := range cases {
		home := t.TempDir()
		path := filepath.Join(home, ".config", "opencode", "opencode.json")
		write(t, path, before)
		validateOpenCode(t, rs, path) // the fixture itself is valid
		if _, err := Sync(home, testSpec(), Options{Only: []string{"opencode"}}); err != nil {
			t.Fatal(err)
		}
		validateOpenCode(t, rs, path)
		text := read(t, path)
		for _, gone := range []string{"url", "headers", "oauth", "identity"} {
			if strings.Contains(text, `"`+gone+`"`) {
				t.Errorf("%s: remote key %q kept:\n%s", name, gone, text)
			}
		}
		keep := map[string][]string{"servers": {`"disabled": true`, `"startup": 5000`, `"codemode": false`}, "legacy": {`"enabled": false`, `"timeout": 3000`}}[name]
		for _, k := range keep {
			if !strings.Contains(text, k) {
				t.Errorf("%s: lost %s:\n%s", name, k, text)
			}
		}
	}
}

func TestSyncJSONRemoteToLocalDropsRemoteKeys(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".kiro", "settings", "mcp.json")
	write(t, path, `{"mcpServers":{"lovemachine":{"type":"http","url":"https://example.invalid/mcp","serverUrl":"https://example.invalid","httpUrl":"https://example.invalid","headers":{"Authorization":"x"},"oauth":{"enabled":true},"env":{"A":"1"},"disabled":false,"autoApprove":["memory_search"],"timeout":1000}}}`)
	if _, err := Sync(home, testSpec(), Options{Only: []string{"kiro"}}); err != nil {
		t.Fatal(err)
	}
	var cfg map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(read(t, path)), &cfg); err != nil {
		t.Fatal(err)
	}
	e := cfg["mcpServers"]["lovemachine"]
	for _, gone := range []string{"type", "url", "serverUrl", "httpUrl", "headers", "oauth"} {
		if _, ok := e[gone]; ok {
			t.Errorf("remote key %q kept: %v", gone, e)
		}
	}
	for _, kept := range []string{"env", "disabled", "autoApprove", "timeout", "command", "args"} {
		if _, ok := e[kept]; !ok {
			t.Errorf("key %q lost: %v", kept, e)
		}
	}
	// A stdio type marker is kept.
	write(t, path, `{"mcpServers":{"lovemachine":{"type":"stdio","command":"old"}}}`)
	if _, err := Sync(home, testSpec(), Options{Only: []string{"kiro"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, path), `"type": "stdio"`) {
		t.Fatal("stdio type dropped")
	}
}

func TestSyncSkipsTrailingContentAfterJSON(t *testing.T) {
	for _, rel := range []string{".kiro/settings/mcp.json", ".config/opencode/opencode.json"} {
		home := t.TempDir()
		path := filepath.Join(home, filepath.FromSlash(rel))
		body := "{\"mcpServers\":{}}\n// keep this note\n"
		if strings.Contains(rel, "opencode") {
			body = "{\"mcp\":{}}\n/* keep this note */\n"
		}
		write(t, path, body)
		client := "kiro"
		if strings.Contains(rel, "opencode") {
			client = "opencode"
		}
		actions, err := Sync(home, testSpec(), Options{Only: []string{client}})
		if !errors.Is(err, ErrNothingSynced) {
			t.Fatalf("%s: err=%v, want ErrNothingSynced", rel, err)
		}
		if read(t, path) != body || len(actions) != 1 || !strings.HasPrefix(actions[0], "skip ") {
			t.Fatalf("%s: trailing content rewritten or not reported: %v\n%s", rel, actions, read(t, path))
		}
	}
}

func TestSyncCodexQuotesDottedName(t *testing.T) {
	home := t.TempDir()
	spec := testSpec()
	spec.Name = "love.machine"
	if _, err := Sync(home, spec, Options{Only: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".codex", "config.toml")
	if text := read(t, path); !strings.Contains(text, `[mcp_servers."love.machine"]`) {
		t.Fatalf("dotted name not quoted:\n%s", text)
	}
	// A hand-written quoted table of the same name is detected.
	home = t.TempDir()
	path = filepath.Join(home, ".codex", "config.toml")
	hand := "[mcp_servers.\"love.machine\"]\ncommand = \"mine\"\n"
	write(t, path, hand)
	if _, err := Sync(home, spec, Options{Only: []string{"codex"}}); !errors.Is(err, ErrNothingSynced) {
		t.Fatalf("err=%v, want ErrNothingSynced", err)
	}
	if read(t, path) != hand {
		t.Fatal("hand-written quoted table was touched")
	}
}

func TestSyncRefusesFileChangedDuringWrite(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".kiro", "settings", "mcp.json")
	write(t, path, `{"mcpServers":{}}`)
	beforeWriteHook = func(p string) {
		if p == path {
			write(t, path, `{"mcpServers":{"someone":{"command":"else"}}}`)
		}
	}
	defer func() { beforeWriteHook = nil }()
	_, err := Sync(home, testSpec(), Options{Only: []string{"kiro"}})
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("want changed-during-sync error, got %v", err)
	}
	if !strings.Contains(read(t, path), "someone") {
		t.Fatal("concurrent edit was overwritten")
	}
}

func TestSyncSerializesConcurrentRuns(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".kiro", "settings", "mcp.json")
	write(t, path, `{"mcpServers":{}}`)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			spec := testSpec()
			spec.Name = fmt.Sprintf("srv%d", i)
			_, err := Sync(home, spec, Options{Only: []string{"kiro"}})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	text := read(t, path)
	for i := 0; i < 8; i++ {
		if !strings.Contains(text, fmt.Sprintf(`"srv%d"`, i)) {
			t.Fatalf("lost srv%d in concurrent sync:\n%s", i, text)
		}
	}
}

// A run that could not write any requested client config must fail, so a
// script does not take "skip" for success.
func TestSyncFailsWhenNothingWasSynced(t *testing.T) {
	cases := map[string]struct {
		client, rel, body string
	}{
		"trailing comment": {"kiro", ".kiro/settings/mcp.json", "{\"mcpServers\":{}}\n// note\n"},
		"commented jsonc":  {"opencode", ".config/opencode/opencode.jsonc", "{\n  // note\n  \"theme\": \"x\",\n}\n"},
		"hand codex table": {"codex", ".codex/config.toml", "[mcp_servers.lovemachine]\ncommand = \"mine\"\n"},
	}
	for name, c := range cases {
		home := t.TempDir()
		path := filepath.Join(home, filepath.FromSlash(c.rel))
		write(t, path, c.body)
		actions, err := Sync(home, testSpec(), Options{Only: []string{c.client}})
		if err == nil || !errors.Is(err, ErrNothingSynced) {
			t.Errorf("%s: err=%v actions=%v, want ErrNothingSynced", name, err, actions)
		}
		if countPrefix(actions, "skip ") != 1 || read(t, path) != c.body {
			t.Errorf("%s: actions=%v or file changed", name, actions)
		}
	}

	// Something written and something skipped: success, with the skip shown.
	home := t.TempDir()
	path := filepath.Join(home, ".kiro", "settings", "mcp.json")
	write(t, path, "{\"mcpServers\":{}}\n// note\n")
	actions, err := Sync(home, testSpec(), Options{Only: []string{"kiro", "claude"}})
	if err != nil || countPrefix(actions, "skip ") != 1 || countPrefix(actions, "wrote ") != 1 {
		t.Fatalf("partial: err=%v actions=%v", err, actions)
	}
}
