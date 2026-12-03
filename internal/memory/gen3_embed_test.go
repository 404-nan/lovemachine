package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

type directionalEmbedder struct {
	fakeEmbedder
	passageCalls int
	queryCalls   int
}

func (f *directionalEmbedder) EmbedPassages(texts []string) ([][]float32, error) {
	f.passageCalls++
	return f.Embed(texts)
}

func (f *directionalEmbedder) EmbedQuery(texts []string) ([][]float32, error) {
	f.queryCalls++
	return f.Embed(texts)
}

func TestRecallUsesPassageAndQueryEmbeddingsWhenEmbedderKnowsThem(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	writeMem(t, repo, "facts.md", "- 2025-01-01: Atlas keeps the harbor lamp lit [source: test; confidence: high]\n")
	fake := &directionalEmbedder{fakeEmbedder: fakeEmbedder{name: "model-a"}}
	if _, err := Recall(repo, "beacon glowing", RecallOptions{IndexPath: idx, Embedder: fake}); err != nil {
		t.Fatal(err)
	}
	if fake.passageCalls == 0 || fake.queryCalls == 0 {
		t.Fatalf("passage/query embed methods were not used: passage=%d query=%d", fake.passageCalls, fake.queryCalls)
	}
}

func TestCommandEmbedderJSONProtocolAndInputType(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "captured.json")
	script := filepath.Join(dir, "embed.sh")
	body := fmt.Sprintf("#!/bin/sh\ncat > %s\nprintf '%%s\\n' '{\"vectors\":[[1,0]]}'\n", fmt.Sprintf("%q", capture))
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	embedder := CommandEmbedder{Command: fmt.Sprintf("%q", script), Model: "model-a"}
	vectors, err := embedder.EmbedQuery([]string{"abc"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) != 1 || len(vectors[0]) != 2 || vectors[0][0] != 1 {
		t.Fatalf("vectors=%v", vectors)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"texts":["abc"]`, `"model":"model-a"`, `"input_type":"query"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("captured request %s missing %s", raw, want)
		}
	}
	if _, err := embedder.EmbedPassages([]string{"abc"}); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"input_type":"passage"`) {
		t.Fatalf("passage request missing input_type: %s", raw)
	}
}

func TestFastembedScriptModelFlagAndE5Prefix(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not available")
	}
	dir := t.TempDir()
	capture := filepath.Join(dir, "captured.json")
	stub := `import json
import os

class TextEmbedding:
    def __init__(self, model_name):
        self.model_name = model_name
    def embed(self, texts):
        with open(os.environ["FASTEMBED_STUB_CAPTURE"], "w") as f:
            json.dump({"model": self.model_name, "texts": list(texts)}, f)
        return [[1.0, 0.0] for _ in texts]
`
	if err := os.WriteFile(filepath.Join(dir, "fastembed.py"), []byte(stub), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join("..", "..", "contrib", "embed", "fastembed_embed.py")
	cmd := exec.Command(python, script, "--model", "sentence-transformers/e5-test")
	cmd.Stdin = strings.NewReader(`{"texts":["alpha","beta"],"model":"payload-model","input_type":"query"}`)
	cmd.Env = append(os.Environ(),
		"PYTHONPATH="+dir+string(os.PathListSeparator)+os.Getenv("PYTHONPATH"),
		"FASTEMBED_STUB_CAPTURE="+capture,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fastembed script failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"vectors"`) {
		t.Fatalf("fastembed script output lacks vectors: %s", out)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Model string   `json:"model"`
		Texts []string `json:"texts"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Model != "sentence-transformers/e5-test" {
		t.Fatalf("--model did not override payload model: %q", got.Model)
	}
	want := []string{"query: alpha", "query: beta"}
	if len(got.Texts) != len(want) {
		t.Fatalf("embedded texts=%v", got.Texts)
	}
	for i := range want {
		if got.Texts[i] != want[i] {
			t.Fatalf("embedded texts=%v, want %v", got.Texts, want)
		}
	}
}
