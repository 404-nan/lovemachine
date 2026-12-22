package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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
		hits, err := Search(context.Background(), repo, c.query, SearchOptions{Limit: 10, Fuzzy: true})
		if err != nil {
			t.Fatalf("%q: %v", c.query, err)
		}
		if len(hits) == 0 || loc(hits[0]) != c.top || hits[0].Match != c.match {
			t.Errorf("%q: top=%v want %s (%s)", c.query, hits, c.top, c.match)
			continue
		}
		if def, _ := Search(context.Background(), repo, c.query, SearchOptions{Limit: 10}); c.match == "fuzzy" && len(def) != 0 {
			t.Errorf("%q: fuzzy lines returned without Fuzzy: %v", c.query, def)
		}
		legacy, _ := SearchExact(context.Background(), repo, c.query, 10)
		if len(legacy) != c.legacyHits {
			t.Errorf("%q: legacy hits=%d want %d", c.query, len(legacy), c.legacyHits)
		}
	}

	hits, _ := Search(context.Background(), repo, "再起動", SearchOptions{Limit: 10})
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
		legacy, err := SearchExact(context.Background(), repo, q, 100)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Search(context.Background(), repo, q, SearchOptions{Limit: 100})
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
	hits, err := Search(context.Background(), repo, "量子コンピュータ", SearchOptions{Limit: 10})
	if err != nil || hits == nil || len(hits) != 0 {
		t.Fatalf("want empty non-nil hits, got %v err=%v", hits, err)
	}
	if _, err := Search(context.Background(), repo, "   ", SearchOptions{Limit: 10}); err == nil {
		t.Fatal("empty query accepted")
	}
	long := strings.Repeat("前置き", 60) + "目印のキーワード" + strings.Repeat("後書き", 60)
	writeMem(t, repo, "topics/long.md", "# 長文\n"+long+"\n")
	hits, _ = Search(context.Background(), repo, "目印", SearchOptions{Limit: 5})
	if len(hits) != 1 || !strings.Contains(hits[0].Snippet, "目印のキーワード") || !strings.HasPrefix(hits[0].Snippet, "…") || !strings.HasSuffix(hits[0].Snippet, "…") {
		t.Fatalf("snippet=%+v", hits)
	}
	if hits[0].Text != truncateUTF8(long, 600) {
		t.Fatal("text field must stay the (600-byte) line, as before")
	}
	// Short lines carry no snippet.
	hits, _ = Search(context.Background(), repo, "りんご", SearchOptions{Limit: 5})
	if len(hits) != 1 || hits[0].Snippet != "" {
		t.Fatalf("short line snippet=%+v", hits)
	}
	hits, _ = Search(context.Background(), repo, "再起動", SearchOptions{Limit: 2})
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
		hits, err := Search(context.Background(), repo, "証明書を更新する手順", SearchOptions{Limit: 10, Fuzzy: true})
		if err != nil || len(hits) == 0 {
			t.Fatalf("hits=%d err=%v", len(hits), err)
		}
	}
	per := time.Since(start) / runs
	t.Logf("search over %d bytes / 20000 lines: %v per query", size, per)
	// README gives about 0.1 s as a guide; allow a busy or slow machine 4x
	// that, and the race detector (5-10x slower) 10x more.
	limit := 400 * time.Millisecond
	if raceEnabled {
		limit *= 10
	}
	if per > limit {
		t.Fatalf("search too slow: %v (limit %v)", per, limit)
	}

	// One 600 KB line and a 999-character query of 500 different one-rune
	// words, all present only at the end of the line: every word must be
	// found in one pass, not one pass per word.
	var words []string
	for i := 0; i < 500; i++ {
		words = append(words, string(rune(0x4E00+i)))
	}
	query := strings.Join(words, " ")
	if n := utf8.RuneCountInString(query); n != 999 {
		t.Fatalf("query is %d runes", n)
	}
	long := t.TempDir()
	writeMem(t, long, "topics/long.md", "# long\n"+strings.Repeat("あ", 200000)+strings.Join(words, "")+"\n")
	for name, run := range map[string]func() ([]SearchHit, error){
		"ranked": func() ([]SearchHit, error) {
			return Search(context.Background(), long, query, SearchOptions{Limit: 5})
		},
		"exact": func() ([]SearchHit, error) { return SearchExact(context.Background(), long, query, 5) },
	} {
		start := time.Now()
		hits, err := run()
		took := time.Since(start)
		t.Logf("%s, 600 KB line, 500-word query: %v", name, took)
		if err != nil || len(hits) != 1 {
			t.Fatalf("%s: hits=%d err=%v", name, len(hits), err)
		}
		if took > limit {
			t.Fatalf("%s: many-word query on a long line took %v (limit %v)", name, took, limit)
		}
	}
}

func BenchmarkSearch(b *testing.B) {
	repo, _ := syntheticRepo(b, 40, 500)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Search(context.Background(), repo, "証明書を更新する手順", SearchOptions{Limit: 10, Fuzzy: true}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestSearchFoldsHalfWidthKatakana(t *testing.T) {
	repo := t.TempDir()
	writeMem(t, repo, "topics/pc.md", "# pc\n- 新しいパソコンのサーバー設定\n- ｷﾞﾀｰ の弦\n")
	for q, want := range map[string]int{"ﾊﾟｿｺﾝ": 2, "ｻｰﾊﾞｰ": 2, "ギター": 3} {
		hits, err := Search(context.Background(), repo, q, SearchOptions{Limit: 5})
		if err != nil || len(hits) != 1 || hits[0].Line != want {
			t.Errorf("%q: hits=%v err=%v want line %d", q, hits, err, want)
		}
	}
}

func TestSearchLongLineLongQueryIsLinear(t *testing.T) {
	repo := t.TempDir()
	long := strings.Repeat("あ", 200000)
	writeMem(t, repo, "topics/long.md", "# long\n"+long+"\n")
	q := strings.Repeat("あ", 999) + "い" // worst case for a naive scan
	start := time.Now()
	if _, err := SearchExact(context.Background(), repo, q, 5); err != nil {
		t.Fatal(err)
	}
	exact := time.Since(start)
	start = time.Now()
	if _, err := Search(context.Background(), repo, q, SearchOptions{Limit: 5}); err != nil {
		t.Fatal(err)
	}
	ranked := time.Since(start)
	t.Logf("200,000-rune line, 1,000-rune query: exact %v, ranked %v", exact, ranked)
	if ranked > 10*exact+300*time.Millisecond {
		t.Fatalf("ranked search %v vs exact %v", ranked, exact)
	}
	start = time.Now()
	_, err := Search(context.Background(), repo, strings.Repeat("あ", 5000)+"い", SearchOptions{Limit: 5})
	if err == nil || time.Since(start) > 300*time.Millisecond {
		t.Fatalf("5,001-rune query: err=%v took %v (want a quick refusal)", err, time.Since(start))
	}
}

func TestSearchStopsWhenCancelled(t *testing.T) {
	repo, _ := syntheticRepo(t, 4, 50)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Search(ctx, repo, "証明書", SearchOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Search err=%v", err)
	}
	if _, err := SearchExact(ctx, repo, "証明書", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("SearchExact err=%v", err)
	}
}

// Cancelling while one very long line is being scanned must stop the scan
// quickly, not after the line is done.
func TestSearchCancelsInsideLongLine(t *testing.T) {
	repo := t.TempDir()
	// 16 M runes of mixed text: folding, bigrams and the substring check all
	// have real work to do on this one line.
	writeMem(t, repo, "topics/huge.md", "# huge\n"+strings.Repeat("サーバーの再起動abc ", 16<<20/12)+"\n")
	var many []string
	for i := 0; i < 150; i++ { // 7 + 150*5 - 1 = 756 runes, under the cap
		many = append(many, fmt.Sprintf("w%03d", i))
	}
	big := t.TempDir()
	writeMem(t, big, "topics/huge.md", "# huge\n"+strings.Repeat("AbCdEf ", 32<<20/7)+strings.Join(many, "")+"\n")
	limit := 300 * time.Millisecond
	if raceEnabled {
		limit *= 10
	}
	for name, run := range map[string]func(context.Context) error{
		"ranked": func(ctx context.Context) error {
			_, err := Search(ctx, repo, "サーバ 再起動 xyz", SearchOptions{})
			return err
		},
		"exact": func(ctx context.Context) error {
			_, err := SearchExact(ctx, big, "abcdef "+strings.Join(many, " "), 5)
			return err
		},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(10*time.Millisecond, cancel)
		start := time.Now()
		err := run(ctx)
		took := time.Since(start)
		t.Logf("%s: returned %v after start (cancel at 10ms)", name, took)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err=%v, want context.Canceled", name, err)
		}
		if took > limit {
			t.Errorf("%s: took %v to stop after cancel (limit %v)", name, took, limit)
		}
	}
}
