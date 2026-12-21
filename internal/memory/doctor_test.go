package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func bigNow() string {
	var b strings.Builder
	b.WriteString("# now\n")
	for i := 0; i < 80; i++ {
		b.WriteString(fmt.Sprintf("- 2026-01-%02d: item %d %s\n", i%28+1, i, strings.Repeat("x", 200)))
	}
	return b.String()
}

func doctorRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	t.Setenv("LOVEMACHINE_STATE_DIR", t.TempDir())
	if err := Init(repo); err != nil {
		t.Fatal(err)
	}
	return repo
}

func findingsOf(rep DoctorReport, check string) []DoctorFinding {
	var out []DoctorFinding
	for _, f := range rep.Findings {
		if f.Check == check {
			out = append(out, f)
		}
	}
	return out
}

func TestDoctorCleanRepo(t *testing.T) {
	repo := doctorRepo(t)
	rep := Doctor(repo, DoctorOptions{})
	if !rep.OK || rep.Errors != 0 || rep.Warnings != 0 || rep.Budget != 14000 || rep.ContextBytes == 0 {
		t.Fatalf("clean repo report: %+v", rep)
	}
	raw, _ := json.Marshal(rep)
	if !strings.Contains(string(raw), `"findings":[]`) {
		t.Fatalf("findings must be an empty list in JSON: %s", raw)
	}
}

func TestDoctorFindsEveryProblem(t *testing.T) {
	repo := doctorRepo(t)
	writeMem(t, repo, "facts.md", "# Facts\n"+
		"- 2026-01-02: 本番は Go 1.25 で動く [source: go.mod; confidence: high]\n"+ // clean
		"- 2026-01-03: 現在は暫定で手動デプロイ [source: ops; confidence: medium]\n"+ // stale words
		"- 2026-01-04: deploy is manual for now [source: ops; confidence: low]\n"+ // stale ASCII
		"- 2026-01-05: [superseded 2026-02-01] 旧サーバーを使う [source: ops; confidence: high]\n"+
		"- ~~2025-12-01: 古い手順~~\n"+
		"- 2026-01-06: 手順は今月の会議で決めた とは書かない [source: 最近の会議; confidence: low]\n") // "今月" in body
	writeMem(t, repo, "big.md", "# big\n"+strings.Repeat("あ", 12000)+"\n")
	writeMem(t, repo, "topics/deep.md", "# deep\n"+strings.Repeat("い", 20000)+"\n") // not top level
	fake := "ghp_" + strings.Repeat("A1b2C3d4E5", 4)                                // invented token shape
	writeMem(t, repo, "topics/leak.md", "- token "+fake+"\n")
	now := bigNow()
	writeMem(t, repo, "now.md", now)

	rep := Doctor(repo, DoctorOptions{})
	if rep.OK || rep.Errors < 2 {
		t.Fatalf("want errors for secret and budget: %+v", rep)
	}
	sec := findingsOf(rep, "secret")
	if len(sec) != 1 || sec[0].File != "topics/leak.md" || strings.Contains(sec[0].Message, fake) {
		t.Fatalf("secret finding=%+v", sec)
	}
	if b := findingsOf(rep, "budget"); len(b) != 1 || b[0].Severity != "error" || rep.ContextBytes <= 14000 {
		t.Fatalf("budget finding=%+v bytes=%d", b, rep.ContextBytes)
	}
	stale := findingsOf(rep, "stale")
	lines := map[int]bool{}
	for _, f := range stale {
		lines[f.Line] = true
	}
	for _, want := range []int{3, 4, 5, 6, 7} {
		if !lines[want] {
			t.Errorf("stale line %d not reported: %+v", want, stale)
		}
	}
	if lines[2] {
		t.Errorf("clean fact reported: %+v", stale)
	}
	for _, f := range stale {
		if f.Line == 7 && strings.Contains(f.Message, "最近") {
			t.Errorf("source tag must not be checked: %+v", f)
		}
	}
	bloat := findingsOf(rep, "bloat")
	if len(bloat) != 1 || bloat[0].File != "big.md" {
		t.Fatalf("bloat=%+v", bloat)
	}
}

func TestDoctorFixCompactsToBudget(t *testing.T) {
	repo := doctorRepo(t)
	now := bigNow()
	writeMem(t, repo, "now.md", now)

	dry := Doctor(repo, DoctorOptions{Fix: true, DryRun: true})
	if dry.Fixed == nil || dry.Fixed.Moved == 0 || dry.OK {
		t.Fatalf("dry fix: %+v", dry)
	}
	if raw, _ := os.ReadFile(filepath.Join(repo, "now.md")); string(raw) != now {
		t.Fatal("dry-run wrote now.md")
	}
	rep := Doctor(repo, DoctorOptions{Fix: true})
	if !rep.OK || rep.Fixed == nil || rep.ContextBytes > 14000 {
		t.Fatalf("fix: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(repo, "archive", "now", "2026-01.md")); err != nil {
		t.Fatalf("archive not written: %v", err)
	}
}
