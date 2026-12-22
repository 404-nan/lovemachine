package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncMCPExitCode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("LOVEMACHINE_STATE_DIR", t.TempDir())
	path := filepath.Join(home, ".kiro", "settings", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"mcpServers\":{}}\n// note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run([]string{"sync-mcp", "--home", home, "--only", "kiro"}, &out, &errb); code == 0 {
		t.Fatalf("only a skipped client: exit 0\nstdout=%s\nstderr=%s", out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "skip ") {
		t.Fatalf("skip not printed: %s", out.String())
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"sync-mcp", "--home", home, "--only", "kiro,claude"}, &out, &errb); code != 0 {
		t.Fatalf("one client written: exit %d\nstdout=%s\nstderr=%s", code, out.String(), errb.String())
	}
}
