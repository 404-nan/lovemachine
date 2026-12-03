package memory

import (
	"path/filepath"
	"testing"
)

func TestRelatedOrdersLinesAndNeighbors(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	writeMem(t, repo, "facts.md",
		"- 2025-01-01: Atlasは赤い灯をBorealisと調べた [source: test; confidence: high]\n"+
			"- 2025-02-01: Atlasは青い灯をBorealisとミナトへ見せた [source: test; confidence: high]\n"+
			"- 2025-01-03: [superseded 2025-01-04] Atlasは丸い灯を#42へ残した [source: test; confidence: high]\n")

	res, err := Related(repo, "atlas", RelatedOptions{IndexPath: idx})
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "atlas" {
		t.Fatalf("normalized name=%q", res.Name)
	}
	if len(res.Lines) != 3 {
		t.Fatalf("want 3 lines, got %+v", res.Lines)
	}
	if res.Lines[0].Line != 2 || res.Lines[1].Line != 3 || res.Lines[2].Line != 1 {
		t.Fatalf("lines are not in effective-date order: %+v", res.Lines)
	}
	if res.Lines[0].Retired || !res.Lines[1].Retired || res.Lines[2].Retired {
		t.Fatalf("retired flags wrong: %+v", res.Lines)
	}
	if len(res.Neighbors) == 0 || res.Neighbors[0].Name != "borealis" || res.Neighbors[0].Count != 2 {
		t.Fatalf("neighbors wrong: %+v", res.Neighbors)
	}
	seen := map[string]bool{}
	for _, neighbor := range res.Neighbors {
		seen[neighbor.Name] = true
		if neighbor.Name == "source" || neighbor.Name == "confidence" || neighbor.Name == "test" || neighbor.Name == "high" {
			t.Fatalf("metadata became a neighbor: %+v", res.Neighbors)
		}
	}
	if !seen["ミナト"] || !seen["#42"] {
		t.Fatalf("missing japanese or issue neighbors: %+v", res.Neighbors)
	}
}
