package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsolidateTextMergesSourcesAndDropsExact(t *testing.T) {
	in := "# x\n" +
		"- 2026-11-01: Same fact。 [source: a; confidence: low]\n" +
		"- 2026-11-03: same fact [source: b; confidence: high]\n" +
		"- plain\n- plain\n" +
		"  - nested stays\n  - nested stays\n" +
		"<!-- bot:start -->\n- 2026-11-01: status\n- 2026-11-01: status\n<!-- bot:end -->\n"
	out, st := ConsolidateText(in)
	if st.MergedEntries != 1 || st.ExactDuplicates != 1 {
		t.Fatalf("stats=%+v\n%s", st, out)
	}
	if !strings.Contains(out, "- 2026-11-03: Same fact。 [source: a / b; confidence: high]") {
		t.Fatalf("merge wrong:\n%s", out)
	}
	if strings.Count(out, "nested stays") != 2 || strings.Count(out, "- 2026-11-01: status") != 2 {
		t.Fatalf("nested or marker block changed:\n%s", out)
	}
}

func TestConsolidateCrossFile(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("LOVEMACHINE_STATE_DIR", t.TempDir())
	line := "- 2026-11-01: shared [source: x; confidence: high]\n"
	files := map[string]string{"core.md": "# c\n" + line, "me.md": "# m\n" + line + "- 2026-11-02: own [source: y; confidence: high]\n", "books/b.md": line}
	for rel, body := range files {
		p := filepath.Join(repo, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, cross, err := Consolidate(repo, false)
	if err != nil || cross != 1 {
		t.Fatalf("cross=%d err=%v", cross, err)
	}
	me, _ := os.ReadFile(filepath.Join(repo, "me.md"))
	if strings.Contains(string(me), "shared") || !strings.Contains(string(me), "own") {
		t.Fatalf("me.md=%s", me)
	}
	book, _ := os.ReadFile(filepath.Join(repo, "books/b.md"))
	if string(book) != line {
		t.Fatal("books must not be touched")
	}
}
