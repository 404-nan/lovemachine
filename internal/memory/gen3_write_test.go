package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func memoryLineNumber(t *testing.T, repo, rel, needle string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	t.Fatalf("line containing %q not found in %s", needle, rel)
	return 0
}

func TestRememberNoopAndAdd(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	t.Setenv("LOVE_EMBED_CMD", "")
	t.Setenv("LOVE_EMBED_MODEL", "")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, err := Append(repo, "topics/decisions.md", "Atlas relay color is red", "test", "high", when); err != nil {
		t.Fatal(err)
	}

	noop, err := Remember(repo, "topics/decisions.md", "Atlas relay color is red", "test", "high", when.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if noop.Action != "noop" {
		t.Fatalf("same fact action=%q, want noop; result=%+v", noop.Action, noop)
	}
	if noop.Match == nil || !strings.Contains(noop.Match.Text, "relay color is red") {
		t.Fatalf("noop must return the matching line: %+v", noop)
	}

	added, err := Remember(repo, "topics/decisions.md", "Atlas relay tone is blue", "test", "high", when.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if added.Action != "add" || !strings.Contains(added.Entry, "Atlas relay tone is blue") {
		t.Fatalf("new fact result=%+v, want add with entry", added)
	}
	if len(added.Similar) == 0 || !strings.Contains(added.Similar[0].Text, "relay color is red") {
		t.Fatalf("add must return supersede candidates: %+v", added.Similar)
	}
	raw, err := os.ReadFile(filepath.Join(repo, "topics/decisions.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "Atlas relay color is red") != 1 {
		t.Fatalf("noop duplicated the old fact:\n%s", raw)
	}
	if !strings.Contains(string(raw), "Atlas relay tone is blue") {
		t.Fatalf("add did not append the new fact:\n%s", raw)
	}
}

func TestSupersedeMarksStandardEntryAndParseEntryReadsIt(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, err := Append(repo, "topics/decisions.md", "Atlas relay color is red", "test", "high", when); err != nil {
		t.Fatal(err)
	}
	lineNo := memoryLineNumber(t, repo, "topics/decisions.md", "Atlas relay color is red")
	markWhen := time.Date(2025, 2, 3, 12, 0, 0, 0, time.UTC)
	changed, err := Supersede(repo, []Ref{{File: "topics/decisions.md", Line: lineNo, Expect: "Atlas relay color is red"}}, "topics/decisions.md:99", markWhen)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 {
		t.Fatalf("changed=%v, want one line", changed)
	}
	wantPrefix := "- 2025-01-01: [superseded 2025-02-03] Atlas relay color is red"
	if !strings.HasPrefix(changed[0], wantPrefix) {
		t.Fatalf("marker position wrong: %q", changed[0])
	}
	if _, ok := parseEntry(changed[0]); !ok {
		t.Fatalf("parseEntry cannot read marked line: %q", changed[0])
	}
	again, err := Supersede(repo, []Ref{{File: "topics/decisions.md", Line: lineNo, Expect: "Atlas relay color is red"}}, "topics/decisions.md:99", markWhen)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(again[0], "[superseded ") != 1 {
		t.Fatalf("second call duplicated the marker: %q", again[0])
	}
}

func TestSupersedeMarksPlainBulletAfterDash(t *testing.T) {
	repo := t.TempDir()
	writeMem(t, repo, "notes.md", "# Notes\n- Atlas temporary note\n")
	when := time.Date(2025, 2, 3, 12, 0, 0, 0, time.UTC)
	changed, err := Supersede(repo, []Ref{{File: "notes.md", Line: 2, Expect: "temporary note"}}, "", when)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0] != "- [retracted 2025-02-03] Atlas temporary note" {
		t.Fatalf("plain bullet marker wrong: %+v", changed)
	}
}

func TestSupersedeExpectMismatchWritesNothing(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "memory")
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, err := Append(repo, "topics/decisions.md", "Atlas relay color is red", "test", "high", when); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "topics/decisions.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lineNo := memoryLineNumber(t, repo, "topics/decisions.md", "Atlas relay color is red")
	_, err = Supersede(repo, []Ref{{File: "topics/decisions.md", Line: lineNo, Expect: "different text"}}, "topics/decisions.md:99", when)
	if err == nil {
		t.Fatal("expect mismatch must fail")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("expect mismatch changed the memory file")
	}
}

func TestSupersedeLeavesStrikethroughRetiredLineUnchanged(t *testing.T) {
	repo := t.TempDir()
	writeMem(t, repo, "notes.md", "# Notes\n- ~~Atlas old note~~\n")
	when := time.Date(2025, 2, 3, 12, 0, 0, 0, time.UTC)
	changed, err := Supersede(repo, []Ref{{File: "notes.md", Line: 2, Expect: "Atlas old note"}}, "notes.md:9", when)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0] != "- ~~Atlas old note~~" {
		t.Fatalf("strikethrough line changed: %+v", changed)
	}
}
