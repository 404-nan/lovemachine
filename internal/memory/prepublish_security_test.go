package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func prepublishInitRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestPrepublishMemoryAppendRejectsSymlinkTarget(t *testing.T) {
	repo := prepublishInitRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	privateText := "outside private notes that must not be copied"
	if err := os.WriteFile(outside, []byte(privateText), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(repo, "topics", "decisions.md")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, target); err != nil {
		t.Fatal(err)
	}
	_, err := Append(repo, "topics/decisions.md", "safe fact", "prepublish test", "high", time.Now())
	if err == nil {
		t.Fatal("append through a symlinked memory file succeeded")
	}
	info, statErr := os.Lstat(target)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if info.Mode().IsRegular() {
		raw, readErr := os.ReadFile(target)
		if readErr == nil && strings.Contains(string(raw), privateText) {
			t.Fatal("append copied outside file content into the memory repository")
		}
	}
}

func TestPrepublishMemoryContextRejectsSymlinkCore(t *testing.T) {
	repo := prepublishInitRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	privateText := "outside private context that must not be served"
	if err := os.WriteFile(outside, []byte(privateText), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(repo, "core.md")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, target); err != nil {
		t.Fatal(err)
	}
	ctx, err := Context(repo, 12000)
	if err == nil {
		t.Fatalf("context through a symlinked core.md succeeded: %q", ctx)
	}
	if strings.Contains(ctx, privateText) {
		t.Fatal("context served outside file content")
	}
}

func TestPrepublishMemoryCheckRejectsSymlinkMarkdown(t *testing.T) {
	repo := prepublishInitRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("clean but outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(repo, "topics", "linked.md")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	problems := Check(repo)
	joined := strings.Join(problems, "\n")
	if !strings.Contains(joined, "linked.md") || !strings.Contains(joined, "regular") {
		t.Fatalf("symlinked markdown was not reported as non-regular: %v", problems)
	}
}

func TestPrepublishConcurrentMemoryAppendKeepsAllEntries(t *testing.T) {
	repo := prepublishInitRepo(t)
	const writers = 12
	const perWriter = 4
	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter)
	for w := 0; w < writers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				_, err := Append(repo, "topics/decisions.md",
					fmt.Sprintf("concurrent fact w%02d-%02d", w, i),
					fmt.Sprintf("prepublish concurrency w%02d", w), "high", time.Now())
				if err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent append failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(repo, "topics", "decisions.md"))
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	missing := 0
	for w := 0; w < writers; w++ {
		for i := 0; i < perWriter; i++ {
			needle := fmt.Sprintf("concurrent fact w%02d-%02d", w, i)
			if !strings.Contains(content, needle) {
				missing++
			}
		}
	}
	if missing != 0 {
		t.Fatalf("concurrent appends lost %d of %d entries", missing, writers*perWriter)
	}
}
