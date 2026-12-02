package memory

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func writeRepo(t *testing.T, core, now string) string {
	t.Helper()
	repo := t.TempDir()
	t.Setenv("LOVEMACHINE_STATE_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(repo, "core.md"), []byte(core), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "now.md"), []byte(now), 0o600); err != nil {
		t.Fatal(err)
	}
	return repo
}

func allLines(t *testing.T, repo string) []string {
	t.Helper()
	var out []string
	for _, rel := range []string{"now.md", "archive/now/2026-11.md", "archive/now/2026-12.md"} {
		raw, err := os.ReadFile(filepath.Join(repo, rel))
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(l, "- ") {
				out = append(out, l)
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestCompactFitsBudgetLosslessly(t *testing.T) {
	long := strings.Repeat("x", 300)
	now := "# now\n\n## Plan\n" +
		"- 2026-12-02: newest " + long + "\n" +
		"- 2026-11-30: middle " + long + "\n" +
		"- 2026-11-28: oldest " + long + "\n" +
		"1. undated priority\n\n" +
		"## Waiting " + KeepMarker + "\n" +
		"- 2026-11-01: pinned " + long + "\n\n" +
		"## Log\n<!-- bot:start -->\n- 2026-11-02 10:00 JST: bot status\n<!-- bot:end -->\n"
	repo := writeRepo(t, "# core\n", now)
	before := allLines(t, repo)

	budget, _ := ContextBytes(repo)
	budget -= 500 // force two moves
	res, err := Compact(repo, CompactOptions{MaxBytes: budget})
	if err != nil {
		t.Fatal(err)
	}
	if res.Moved != 2 || res.BytesAfter > budget {
		t.Fatalf("moved=%d after=%d budget=%d", res.Moved, res.BytesAfter, budget)
	}
	got, _ := os.ReadFile(filepath.Join(repo, "now.md"))
	text := string(got)
	for _, want := range []string{"newest", "undated priority", "pinned", "bot status"} {
		if !strings.Contains(text, want) {
			t.Fatalf("now.md lost %q:\n%s", want, text)
		}
	}
	for _, gone := range []string{"oldest", "middle"} {
		if strings.Contains(text, gone) {
			t.Fatalf("now.md kept %q", gone)
		}
	}
	if after := allLines(t, repo); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("lines changed\nbefore=%v\nafter=%v", before, after)
	}
	if problems := CheckBudget(repo, budget); len(problems) != 0 {
		t.Fatal(problems)
	}
	// Idempotent.
	res, err = Compact(repo, CompactOptions{MaxBytes: budget})
	if err != nil || res.Moved != 0 {
		t.Fatalf("second compact moved=%d err=%v", res.Moved, err)
	}
}

func TestCompactOlderThanDedupeAndDryRun(t *testing.T) {
	now := "# now\n\n## 記録\n- 2026-12-01: recent\n- 2026-11-01: old\n- 2026-11-01: old\n"
	repo := writeRepo(t, "# core\n", now)
	ref := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	res, err := Compact(repo, CompactOptions{MaxBytes: 1 << 20, OlderThan: 7, Now: ref, DryRun: true})
	if err != nil || res.Moved != 1 || res.Deduped != 1 {
		t.Fatalf("dry run res=%+v err=%v", res, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(repo, "now.md")); string(raw) != now {
		t.Fatal("dry run wrote now.md")
	}
	if _, err := Compact(repo, CompactOptions{MaxBytes: 1 << 20, OlderThan: 7, Now: ref}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "now.md"))
	if strings.Contains(string(raw), "old") || !strings.Contains(string(raw), "recent") {
		t.Fatalf("now.md=%s", raw)
	}
	arch, _ := os.ReadFile(filepath.Join(repo, "archive/now/2026-11.md"))
	if strings.Count(string(arch), "- 2026-11-01: old") != 1 {
		t.Fatalf("archive=%s", arch)
	}
}

func TestCompactFailsWhenPinnedContentTooBig(t *testing.T) {
	repo := writeRepo(t, "# core\n", "# now\n\n## 待ち "+KeepMarker+"\n- 2026-11-01: "+strings.Repeat("y", 400)+"\n")
	if _, err := Compact(repo, CompactOptions{MaxBytes: 100}); err == nil {
		t.Fatal("expected budget error")
	}
	if problems := CheckBudget(repo, 100); len(problems) == 0 {
		t.Fatal("expected budget problem")
	}
}
