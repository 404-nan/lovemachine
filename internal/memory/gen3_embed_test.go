package memory

import (
	"path/filepath"
	"strings"
	"testing"
)

type fakeEmbedder struct {
	name        string
	calls       int
	embedCounts map[string]int
}

func (f *fakeEmbedder) Name() string { return f.name }

func (f *fakeEmbedder) Embed(texts []string) ([][]float32, error) {
	f.calls++
	if f.embedCounts == nil {
		f.embedCounts = map[string]int{}
	}
	out := make([][]float32, 0, len(texts))
	for _, text := range texts {
		f.embedCounts[text]++
		if strings.Contains(text, "harbor lamp") || strings.Contains(text, "beacon glowing") {
			out = append(out, []float32{1, 0})
		} else {
			out = append(out, []float32{0, 1})
		}
	}
	return out, nil
}

func TestRecallUsesEmbedderAsFourthRank(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	target := "- 2025-01-01: Atlas keeps the harbor lamp lit [source: test; confidence: high]"
	writeMem(t, repo, "facts.md", target+"\n- 2025-01-02: Borealis paints wooden cubes [source: test; confidence: high]\n")
	fake := &fakeEmbedder{name: "model-a"}

	res, err := Recall(repo, "beacon glowing at night", RecallOptions{IndexPath: idx, Limit: 3, Embedder: fake})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Text, "harbor lamp") {
		t.Fatalf("embedding-only line must be first, got %+v", res.Hits)
	}
	if fake.calls == 0 || fake.embedCounts[target] != 1 {
		t.Fatalf("memory lines must be embedded once, calls=%d counts=%v", fake.calls, fake.embedCounts)
	}
	if _, err := Recall(repo, "beacon glowing at night", RecallOptions{IndexPath: idx, Limit: 3, Embedder: fake}); err != nil {
		t.Fatal(err)
	}
	if fake.embedCounts[target] != 1 {
		t.Fatalf("same model re-embedded an existing line: counts=%v", fake.embedCounts)
	}
}

func TestRecallRebuildsVectorsWhenEmbedderModelChanges(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	line := "- 2025-01-01: Atlas keeps the harbor lamp lit [source: test; confidence: high]"
	writeMem(t, repo, "facts.md", line+"\n")
	fake := &fakeEmbedder{name: "model-a"}
	if _, err := Recall(repo, "beacon glowing", RecallOptions{IndexPath: idx, Embedder: fake}); err != nil {
		t.Fatal(err)
	}
	if fake.embedCounts[line] != 1 {
		t.Fatalf("first model embedded line %d times, want 1", fake.embedCounts[line])
	}
	fake.name = "model-b"
	if _, err := Recall(repo, "beacon glowing", RecallOptions{IndexPath: idx, Embedder: fake}); err != nil {
		t.Fatal(err)
	}
	if fake.embedCounts[line] != 2 {
		t.Fatalf("model change must rebuild vectors, count=%d", fake.embedCounts[line])
	}
}

func TestRecallDoesNotEmbedWhenCommandEmbedderIsUnset(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	t.Setenv("LOVE_EMBED_CMD", "")
	t.Setenv("LOVE_EMBED_MODEL", "")
	writeMem(t, repo, "facts.md", "# Facts\n- 2025-01-01: Atlas keeps the harbor lamp lit [source: test; confidence: high]\n")
	if _, err := Recall(repo, "harbor lamp", RecallOptions{IndexPath: idx}); err != nil {
		t.Fatal(err)
	}
	db, err := openIndex(idx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var vectors int
	if err := db.QueryRow(`select count(*) from vec`).Scan(&vectors); err != nil {
		t.Fatal(err)
	}
	if vectors != 0 {
		t.Fatalf("vec rows exist without LOVE_EMBED_CMD: %d", vectors)
	}
	var model string
	if err := db.QueryRow(`select v from meta where k='embed_model'`).Scan(&model); err == nil {
		t.Fatalf("embed_model is set without LOVE_EMBED_CMD: %q", model)
	}
}
