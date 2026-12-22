package memory

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestListReadSearch(t *testing.T) {
	repo := t.TempDir()
	for rel, body := range map[string]string{
		"core.md":            "# core\n",
		"now.md":             "# now\n- 2026-12-02: LoveMachine migration\n",
		"books/design.md":    "# design\nGlass is out\n",
		".git/HEAD.md":       "hidden",
		"archive/now/x.md":   "- 2026-11-01: old loveMACHINE note\n",
		"skills/a/notes.txt": "not markdown",
	} {
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := ListFiles(repo)
	if err != nil || len(files) != 4 {
		t.Fatalf("files=%v err=%v", files, err)
	}
	text, err := Read(repo, "books/design.md", 0)
	if err != nil || text != "# design\nGlass is out\n" {
		t.Fatalf("read=%q err=%v", text, err)
	}
	if _, err := Read(repo, "../etc/passwd.md", 0); err == nil {
		t.Fatal("escape allowed")
	}
	if _, err := Read(repo, "skills/a/notes.txt", 0); err == nil {
		t.Fatal("non-markdown allowed")
	}
	hits, err := Search(context.Background(), repo, "lovemachine", SearchOptions{Limit: 10})
	if err != nil || len(hits) != 2 {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
	hits, _ = Search(context.Background(), repo, "lovemachine migration", SearchOptions{Limit: 10})
	if len(hits) != 1 || hits[0].File != "now.md" || hits[0].Line != 2 {
		t.Fatalf("hits=%v", hits)
	}
}
