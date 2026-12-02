package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeMem(t *testing.T, repo, rel, body string) {
	t.Helper()
	p := filepath.Join(repo, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestContentWordsJapanese(t *testing.T) {
	ws, err := contentWords("猫のタマは毎朝ベランダで日向ぼっこをしていました")
	if err != nil {
		t.Fatal(err)
	}
	joined := " " + strings.Join(ws, " ") + " "
	for _, want := range []string{" 猫 ", " タマ ", " ベランダ "} {
		if !strings.Contains(joined, want) {
			t.Fatalf("content words %q missing %q", ws, want)
		}
	}
	if strings.Contains(joined, " する ") {
		t.Fatalf("stop word kept: %q", ws)
	}
}

func TestRecallNaturalQuestionAndRefresh(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	writeMem(t, repo, "pets.md", "# ペット\n- 2025-04-01: 猫のタマは黒い\n- 2026-03-10: 猫のタマは白い首輪をつけている\n")
	writeMem(t, repo, "food.md", "# 食べ物\n- 好きな果物はりんご\n")
	writeMem(t, repo, ".lovemachine/secret.md", "- 猫のタマの秘密\n")

	res, err := Recall(repo, "タマはどんな首輪をしている？", RecallOptions{IndexPath: idx})
	if err != nil {
		t.Fatal(err)
	}
	if res.NotFound || len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Text, "首輪") {
		t.Fatalf("want collar line first, got %+v", res.Hits)
	}
	for _, h := range res.Hits {
		if strings.HasPrefix(h.File, ".lovemachine") {
			t.Fatalf("indexed skipped dir: %+v", h)
		}
	}

	// Budget keeps at least one line but stops before exceeding.
	small, err := Recall(repo, "猫 タマ", RecallOptions{IndexPath: idx, Budget: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(small.Hits) != 1 {
		t.Fatalf("budget: want 1 hit, got %d", len(small.Hits))
	}

	// Newer dated line ranks first when both match equally.
	both, err := Recall(repo, "猫のタマ", RecallOptions{IndexPath: idx})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(both.Hits[0].Text, "2026-03-10") {
		t.Fatalf("recency: want 2026 line first, got %+v", both.Hits)
	}

	// Editing a file is picked up without an explicit rebuild.
	time.Sleep(10 * time.Millisecond)
	writeMem(t, repo, "food.md", "# 食べ物\n- 好きな果物はみかんに変わった\n")
	res, err = Recall(repo, "好きな果物は？", RecallOptions{IndexPath: idx})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Text, "みかん") {
		t.Fatalf("refresh: got %+v", res.Hits)
	}
	for _, h := range res.Hits {
		if strings.Contains(h.Text, "りんご") {
			t.Fatalf("stale line survived refresh: %+v", h)
		}
	}

	// Removing a file drops its lines.
	if err := os.Remove(filepath.Join(repo, "food.md")); err != nil {
		t.Fatal(err)
	}
	st, err := RefreshIndex(repo, idx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Removed != 1 {
		t.Fatalf("want 1 removed, got %+v", st)
	}

	// With a coverage floor, an unrelated question comes back not found.
	none, err := Recall(repo, "車の車検はいつ？", RecallOptions{IndexPath: idx, MinCoverage: 0.4})
	if err != nil {
		t.Fatal(err)
	}
	if !none.NotFound {
		t.Fatalf("want not found, got %+v", none.Hits)
	}
}
