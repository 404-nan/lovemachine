package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// All fixture text is invented for the test.
func searchFixture(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	writeMem(t, repo, "facts.md", "# 事実\n"+
		"- 2026-01-10: 本番サーバーは毎週日曜 3:00 に再起動する [source: 手順書; confidence: high]\n"+
		"- 2026-01-12: バックアップは restic で毎晩取る [source: cron; confidence: high]\n")
	writeMem(t, repo, "core.md", "# core\n- サーバの設定変更は必ず PR を通す\n")
	writeMem(t, repo, "now.md", "# now\n- 2026-02-01: ＧＰＵ ドライバの更新を待っている\n")
	writeMem(t, repo, "topics/ops.md", "# 運用\n## 再起動の手順\n- systemctl restart love を使う\n- 再起動の前にチャットへ知らせる\n")
	writeMem(t, repo, "topics/food.md", "# 食べ物\n- りんごが好き\n- 朝はパン\n")
	writeMem(t, repo, "archive/now/2025-01.md", "# now archive 2025-01\n- 2025-01-01: 本番サーバーは毎日再起動していた\n")
	var noise strings.Builder
	noise.WriteString("# 雑記\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&noise, "- メモ %d: 会議の議事録を共有フォルダに置いた\n", i)
	}
	writeMem(t, repo, "topics/notes.md", noise.String())
	return repo
}

func loc(h SearchHit) string { return fmt.Sprintf("%s:%d", h.File, h.Line) }

func TestSearchRanksVariantsAndFilePriority(t *testing.T) {
	repo := searchFixture(t)
	cases := []struct {
		query, top, match string
		legacyHits        int // what the pre-0.2 substring search finds
	}{
		{"サーバー 再起動", "facts.md:2", "exact", 2},        // long-vowel variant also finds core/now spelling
		{"gpu ドライバー", "now.md:2", "exact", 0},         // full-width ＧＰＵ, ドライバ without ー
		{"リンゴ", "topics/food.md:2", "exact", 0},       // katakana query, hiragana text
		{"バックアップの取り方", "facts.md:3", "fuzzy", 0},      // paraphrase
		{"再起動の段取り", "topics/ops.md:2", "fuzzy", 0},    // paraphrase: 段取り ≈ the 再起動の手順 heading
		{"restarting", "topics/ops.md:3", "fuzzy", 0}, // English inflection
		{"再起動", "facts.md:2", "exact", 4},             // facts.md above topics and archive
		{"再起動 手順", "topics/ops.md:2", "exact", 2},     // heading line
	}
	for _, c := range cases {
		hits, err := Search(repo, c.query, 10)
		if err != nil {
			t.Fatalf("%q: %v", c.query, err)
		}
		if len(hits) == 0 || loc(hits[0]) != c.top || hits[0].Match != c.match {
			t.Errorf("%q: top=%v want %s (%s)", c.query, hits, c.top, c.match)
			continue
		}
		legacy, _ := SearchExact(repo, c.query, 10)
		if len(legacy) != c.legacyHits {
			t.Errorf("%q: legacy hits=%d want %d", c.query, len(legacy), c.legacyHits)
		}
	}

	hits, _ := Search(repo, "再起動", 10)
	last := hits[len(hits)-1]
	if last.File != "archive/now/2025-01.md" {
		t.Fatalf("archive should rank last: %v", hits)
	}
	for _, h := range hits {
		if h.File == "topics/ops.md" && h.Line == 4 && h.Heading != "再起動の手順" {
			t.Fatalf("heading not reported: %+v", h)
		}
	}
}

func TestSearchKeepsEveryLegacyHit(t *testing.T) {
	repo := searchFixture(t)
	writeMem(t, repo, "topics/marks.md", "# marks\n- 長音 ー だけ\n- 波 〜 だけ\n")
	for _, q := range []string{"サーバー", "restic", "love", "再起動", "PR", "議事録", "2026-01", "3:00", "core", "ー", "〜 だけ", "#", "-"} {
		legacy, err := SearchExact(repo, q, 100)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Search(repo, q, 100)
		if err != nil {
			t.Fatal(err)
		}
		have := map[string]bool{}
		for _, h := range got {
			have[loc(h)] = true
			if h.Match != "exact" {
				t.Fatalf("%q: fuzzy hit while exact hits exist: %+v", q, h)
			}
		}
		for _, h := range legacy {
			if !have[loc(h)] {
				t.Errorf("%q: ranked search lost legacy hit %s", q, loc(h))
			}
		}
	}
}

func TestSearchNotFoundEmptyAndSnippet(t *testing.T) {
	repo := searchFixture(t)
	hits, err := Search(repo, "量子コンピュータ", 10)
	if err != nil || hits == nil || len(hits) != 0 {
		t.Fatalf("want empty non-nil hits, got %v err=%v", hits, err)
	}
	if _, err := Search(repo, "   ", 10); err == nil {
		t.Fatal("empty query accepted")
	}
	long := strings.Repeat("前置き", 60) + "目印のキーワード" + strings.Repeat("後書き", 60)
	writeMem(t, repo, "topics/long.md", "# 長文\n"+long+"\n")
	hits, _ = Search(repo, "目印", 5)
	if len(hits) != 1 || !strings.Contains(hits[0].Snippet, "目印のキーワード") || !strings.HasPrefix(hits[0].Snippet, "…") || !strings.HasSuffix(hits[0].Snippet, "…") {
		t.Fatalf("snippet=%+v", hits)
	}
	if hits[0].Text != truncateUTF8(long, 600) {
		t.Fatal("text field must stay the (600-byte) line, as before")
	}
	// Short lines carry no snippet.
	hits, _ = Search(repo, "りんご", 5)
	if len(hits) != 1 || hits[0].Snippet != "" {
		t.Fatalf("short line snippet=%+v", hits)
	}
	hits, _ = Search(repo, "再起動", 2)
	if len(hits) != 2 {
		t.Fatalf("limit ignored: %d", len(hits))
	}
}

func syntheticRepo(t testing.TB, files, lines int) (string, int) {
	repo := t.TempDir()
	words := []string{"サーバー", "再起動", "バックアップ", "配信", "設定", "deploy", "restic", "会議", "議事録", "ログ", "監視", "通知", "証明書", "更新", "手順"}
	size := 0
	for f := 0; f < files; f++ {
		var b strings.Builder
		fmt.Fprintf(&b, "# file %d\n", f)
		for l := 0; l < lines; l++ {
			fmt.Fprintf(&b, "- 2026-%02d-%02d: %sの%sを%sした件 %d [source: test; confidence: medium]\n",
				l%12+1, l%28+1, words[(f+l)%len(words)], words[(l*7)%len(words)], words[(f*3+l)%len(words)], l)
		}
		size += b.Len()
		p := filepath.Join(repo, "topics", fmt.Sprintf("t%03d.md", f))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return repo, size
}

func TestSearchSpeed(t *testing.T) {
	repo, size := syntheticRepo(t, 40, 500) // 20,000 lines
	start := time.Now()
	const runs = 3
	for i := 0; i < runs; i++ {
		hits, err := Search(repo, "証明書を更新する手順", 10)
		if err != nil || len(hits) == 0 {
			t.Fatalf("hits=%d err=%v", len(hits), err)
		}
	}
	per := time.Since(start) / runs
	t.Logf("search over %d bytes / 20000 lines: %v per query", size, per)
	if per > 2*time.Second { // generous for -race on slow CI
		t.Fatalf("search too slow: %v", per)
	}
}

func BenchmarkSearch(b *testing.B) {
	repo, _ := syntheticRepo(b, 40, 500)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Search(repo, "証明書を更新する手順", 10); err != nil {
			b.Fatal(err)
		}
	}
}
