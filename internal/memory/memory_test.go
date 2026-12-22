package memory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitCreatesPortableMemoryLayout(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"core.md",
		"now.md",
		"README.md",
		"topics/decisions.md",
		"topics/preferences.md",
		"topics/errors.md",
		"skills/memory-write/SKILL.md",
		"skills/worker-handoff/SKILL.md",
	} {
		if _, err := os.Stat(filepath.Join(repo, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	readme, err := os.ReadFile(filepath.Join(repo, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "topics/decisions.md") || !strings.Contains(string(readme), "core.md") {
		t.Fatalf("README does not contain the topic map: %q", readme)
	}
	before, err := os.ReadFile(filepath.Join(repo, "core.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(repo, "core.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("Init must be idempotent and must not overwrite existing memory")
	}
}

func TestAppendWritesStandardizedLine(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	entry, err := Append(repo, "topics/decisions.md", "Use append-only memory for agent work", "unit test", "high", when)
	if err != nil {
		t.Fatal(err)
	}
	want := "- 2026-03-02: Use append-only memory for agent work [source: unit test; confidence: high]"
	if entry != want {
		t.Fatalf("entry=%q, want %q", entry, want)
	}
	raw, err := os.ReadFile(filepath.Join(repo, "topics/decisions.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), want) {
		t.Fatalf("memory file does not contain entry: %q", raw)
	}
}

func TestAppendRejectsSecretsPIIAndPathEscape(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	secret := "ghp_" + strings.Repeat("aA1", 20)
	if _, err := Append(repo, "topics/decisions.md", "token "+secret, "unit test", "high", when); err == nil {
		t.Fatal("append accepted a secret")
	}
	if _, err := Append(repo, "topics/decisions.md", "mail me at person@example.com", "unit test", "high", when); err == nil {
		t.Fatal("append accepted PII")
	}
	if _, err := Append(repo, "../outside.md", "hello", "unit test", "high", when); err == nil {
		t.Fatal("append accepted path escape")
	}
	raw, err := os.ReadFile(filepath.Join(repo, "topics/decisions.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "person@example.com") {
		t.Fatalf("rejected content was written: %q", raw)
	}
}

func TestContextAndHookOutputContainCoreAndNow(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "core.md"), []byte("core truth"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "now.md"), []byte("current work"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, err := Context(repo, 12000)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ctx, "===== core.md =====") || !strings.Contains(ctx, "core truth") || !strings.Contains(ctx, "===== now.md =====") || !strings.Contains(ctx, "current work") {
		t.Fatalf("context missing core/now: %q", ctx)
	}
	hook, err := HookOutput(repo, 12000)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(hook), &decoded); err != nil {
		t.Fatalf("hook output is not JSON: %v", err)
	}
	if decoded.HookSpecificOutput.HookEventName != "SessionStart" {
		t.Fatalf("hookEventName=%q", decoded.HookSpecificOutput.HookEventName)
	}
	if !strings.Contains(decoded.HookSpecificOutput.AdditionalContext, "core truth") {
		t.Fatalf("hook context missing core: %q", decoded.HookSpecificOutput.AdditionalContext)
	}
}

func TestCheckValidatesLayoutAndSecrets(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	if problems := Check(repo); len(problems) != 0 {
		t.Fatalf("fresh init has problems: %v", problems)
	}
	secret := "sk-" + strings.Repeat("aA1", 20)
	if err := os.WriteFile(filepath.Join(repo, "now.md"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	problems := Check(repo)
	if len(problems) == 0 {
		t.Fatal("Check missed a secret in now.md")
	}
}

func TestCheckIgnoresSlugButCatchesRealKey(t *testing.T) {
	repo := t.TempDir()
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	slug := "- 2026-01-15: see /tmp/example/notes/server-task-2026-01-15-weekly-report.md\n"
	if err := os.WriteFile(filepath.Join(repo, "topics", "errors.md"), []byte("# e\n"+slug), 0o600); err != nil {
		t.Fatal(err)
	}
	if problems := Check(repo); len(problems) != 0 {
		t.Fatalf("slug flagged: %v", problems)
	}
	key := "sk-" + "proj" + strings.Repeat("Ab3Xy9", 6)
	if err := os.WriteFile(filepath.Join(repo, "topics", "errors.md"), []byte("# e\nkey "+key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if problems := Check(repo); len(problems) == 0 {
		t.Fatal("real key not flagged")
	}
}

func TestInitCreatesFactsWithPriorityNote(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	facts, err := os.ReadFile(filepath.Join(repo, "facts.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme, _ := os.ReadFile(filepath.Join(repo, "README.md"))
	if !strings.Contains(string(readme), "facts.md") || !strings.Contains(string(facts), "## Records") {
		t.Fatalf("facts.md / README note missing:\n%s\n%s", facts, readme)
	}
	if rep := Doctor(repo, DoctorOptions{}); !rep.OK || rep.Warnings != 0 {
		t.Fatalf("fresh repo is not clean: %+v", rep)
	}
}
