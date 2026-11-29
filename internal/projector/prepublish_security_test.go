package projector

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrepublishProjectorRejectsSymlinkMarkdown(t *testing.T) {
	src := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.md")
	privateText := "outside private projection content"
	if err := os.WriteFile(outside, []byte(privateText), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(src, "linked.md")); err != nil {
		t.Fatal(err)
	}
	p, err := Build(src, time.Now())
	if err == nil {
		t.Fatalf("projector accepted symlinked markdown: %+v", p)
	}
	if strings.Contains(err.Error(), privateText) {
		t.Fatal("projector error leaks outside content")
	}
}
