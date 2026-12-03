package memory

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runGit(t *testing.T, repo string, extraEnv []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func commitAll(t *testing.T, repo, date string) {
	t.Helper()
	runGit(t, repo, nil, "add", ".")
	runGit(t, repo, []string{
		"GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_DATE=" + date,
	}, "-c", "user.name=Test Person", "-c", "user.email=test@example.invalid", "commit", "-m", "memory")
}

func TestRecallUsesWriteDateAndMarksSuperseded(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	runGit(t, repo, nil, "init")
	writeMem(t, repo, "facts.md", "# Facts\n- 2025-01-01: Atlas orbit color is red [source: test; confidence: high]\n")
	commitAll(t, repo, "2025-01-01T12:00:00+00:00")
	writeMem(t, repo, "facts.md", "# Facts\n- 2025-01-01: Atlas orbit color is red [source: test; confidence: high]\n- 2025-01-01: Atlas orbit color is blue [source: test; confidence: high]\n")
	commitAll(t, repo, "2025-02-01T12:00:00+00:00")

	res, err := Recall(repo, "Atlas orbit color", RecallOptions{IndexPath: idx, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) < 2 {
		t.Fatalf("want at least two hits, got %+v", res.Hits)
	}
	if !strings.Contains(res.Hits[0].Text, "blue") {
		t.Fatalf("newer written line must be first, got %+v", res.Hits)
	}
	if res.Hits[0].Date != 20250201 {
		t.Fatalf("effective date of first hit = %d, want commit day 20250201", res.Hits[0].Date)
	}
	var red *RecallHit
	for i := range res.Hits {
		if strings.Contains(res.Hits[i].Text, "red") {
			red = &res.Hits[i]
		}
	}
	if red == nil {
		t.Fatalf("old red line missing from hits: %+v", res.Hits)
	}
	if red.SupersededBy != "facts.md:3" {
		t.Fatalf("red superseded_by=%q, want facts.md:3; hits=%+v", red.SupersededBy, res.Hits)
	}
}

func TestRecallRetiresExplicitlyMarkedLines(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	writeMem(t, repo, "facts.md", "# Facts\n- 2025-01-01: [superseded 2025-02-01] Borealis gate is open [source: test; confidence: high]\n- 2025-01-02: Borealis gate is closed [source: test; confidence: high]\n")

	res, err := Recall(repo, "Borealis gate status", RecallOptions{IndexPath: idx, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 2 {
		t.Fatalf("want two hits, got %+v", res.Hits)
	}
	if !strings.Contains(res.Hits[0].Text, "closed") || res.Hits[0].Retired {
		t.Fatalf("unretired closed line must be first, got %+v", res.Hits)
	}
	if !strings.Contains(res.Hits[1].Text, "open") || !res.Hits[1].Retired {
		t.Fatalf("marked open line must be retired and last, got %+v", res.Hits)
	}
}

func TestRecallEntityRankFindsProperNounWithDifferentWords(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	var filler strings.Builder
	filler.WriteString("# Facts\n")
	filler.WriteString("- 2025-03-01: ミナトは灯台の鍵を預かっている\n")
	filler.WriteString("- 2025-03-02: 朝の予定は駅前で決める\n")
	for i := 1; i <= 20; i++ {
		filler.WriteString(fmt.Sprintf("- 2025-03-03: filler%d uses unrelated plain words\n", i))
	}
	writeMem(t, repo, "facts.md", filler.String())

	res, err := Recall(repo, "ミナトの朝の予定は？", RecallOptions{IndexPath: idx, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Text, "灯台の鍵") {
		t.Fatalf("entity-only line must be first, got %+v", res.Hits)
	}
}

func TestRecallTreatsUncommittedGitLinesAsWrittenToday(t *testing.T) {
	repo := t.TempDir()
	idx := filepath.Join(t.TempDir(), "idx.db")
	runGit(t, repo, nil, "init")
	writeMem(t, repo, "facts.md", "- 2025-01-01: Atlas orbit color is red [source: test; confidence: high]\n")
	commitAll(t, repo, "2025-01-01T12:00:00+00:00")
	writeMem(t, repo, "facts.md", "- 2025-01-01: Atlas orbit color is red [source: test; confidence: high]\n- 2025-01-01: Atlas orbit color is blue [source: test; confidence: high]\n")
	res, err := Recall(repo, "Atlas orbit color", RecallOptions{IndexPath: idx, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || !strings.Contains(res.Hits[0].Text, "blue") {
		t.Fatalf("uncommitted blue line must be first, got %+v", res.Hits)
	}
	today := dateInt(time.Now())
	if res.Hits[0].Date != today {
		t.Fatalf("uncommitted line effective date=%d, want today %d", res.Hits[0].Date, today)
	}
}
