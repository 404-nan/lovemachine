package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/404-nan/lovemachine/internal/memory"
)

func runMemoryCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runMemory(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func cliLineNumber(t *testing.T, repo, rel, needle string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	t.Fatalf("line containing %q not found", needle)
	return 0
}

func TestMemoryGen3CLIRememberSupersedeRelated(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	t.Setenv("LOVEMACHINE_STATE_DIR", t.TempDir())
	t.Setenv("LOVE_EMBED_CMD", "")
	t.Setenv("LOVE_EMBED_MODEL", "")
	if err := memory.Init(repo); err != nil {
		t.Fatal(err)
	}
	code, out, errout := runMemoryCLI(t, "remember", "--repo", repo, "--source", "test", "--confidence", "high", "--json", "topics/decisions.md", "Atlas relay color is red")
	if code != 0 {
		t.Fatalf("remember exit=%d stderr=%s", code, errout)
	}
	var remembered memory.RememberResult
	if err := json.Unmarshal([]byte(out), &remembered); err != nil {
		t.Fatalf("remember output is not JSON: %v\n%s", err, out)
	}
	if remembered.Action != "add" {
		t.Fatalf("first remember action=%q", remembered.Action)
	}
	code, out, errout = runMemoryCLI(t, "remember", "--repo", repo, "--source", "test", "--confidence", "high", "--json", "topics/decisions.md", "Atlas relay color is red")
	if code != 0 {
		t.Fatalf("second remember exit=%d stderr=%s", code, errout)
	}
	remembered = memory.RememberResult{}
	if err := json.Unmarshal([]byte(out), &remembered); err != nil {
		t.Fatal(err)
	}
	if remembered.Action != "noop" {
		t.Fatalf("second remember action=%q", remembered.Action)
	}

	line := cliLineNumber(t, repo, "topics/decisions.md", "Atlas relay color is red")
	ref := "topics/decisions.md:" + strconv.Itoa(line)
	code, out, errout = runMemoryCLI(t, "supersede", "--repo", repo, "--expect", "Atlas relay color is red", "--by", "topics/decisions.md:99", "--json", ref)
	if code != 0 {
		t.Fatalf("supersede exit=%d stderr=%s", code, errout)
	}
	var superseded struct {
		Changed []string `json:"changed"`
	}
	if err := json.Unmarshal([]byte(out), &superseded); err != nil {
		t.Fatalf("supersede output is not JSON: %v\n%s", err, out)
	}
	if len(superseded.Changed) != 1 || !strings.Contains(superseded.Changed[0], "[superseded ") {
		t.Fatalf("supersede changed=%v", superseded.Changed)
	}

	code, out, errout = runMemoryCLI(t, "related", "--repo", repo, "--json", "Atlas")
	if code != 0 {
		t.Fatalf("related exit=%d stderr=%s", code, errout)
	}
	var related memory.RelatedResult
	if err := json.Unmarshal([]byte(out), &related); err != nil {
		t.Fatalf("related output is not JSON: %v\n%s", err, out)
	}
	if len(related.Lines) != 1 || !related.Lines[0].Retired {
		t.Fatalf("related lines=%+v", related.Lines)
	}
}
