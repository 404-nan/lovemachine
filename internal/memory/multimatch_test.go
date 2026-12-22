package memory

import (
	"context"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMatcherAgreesWithNaive(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	alpha := []string{"a", "b", "あ", "い", "ア", "漢", "😀"}
	word := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteString(alpha[rng.Intn(len(alpha))])
		}
		return b.String()
	}
	var sc scratch
	for round := 0; round < 3000; round++ {
		text := word(rng.Intn(40))
		var pats [][]byte
		for i := rng.Intn(6) + 1; i > 0; i-- {
			pats = append(pats, []byte(word(rng.Intn(4)))) // 0 = empty word, matches at 0 like strings.Index
		}
		pats = dedupe(pats)
		m := newMatcher(pats)

		wantAll, wantFirst := true, -1
		for _, p := range pats {
			idx := strings.Index(text, string(p))
			if idx < 0 {
				wantAll = false
				continue
			}
			if at := utf8.RuneCountInString(text[:idx]); wantFirst < 0 || at < wantFirst {
				wantFirst = at
			}
		}
		first, all := m.allRunes([]rune(text), &sc, nil)
		if all != wantAll || (all && first != wantFirst) {
			t.Fatalf("text=%q pats=%q: got (%d,%v) want (%d,%v)", text, pats, first, all, wantFirst, wantAll)
		}
		if got := feedChunks(m.start(&sc), text, nil, nil); got != wantAll {
			t.Fatalf("bytes: text=%q pats=%q: got %v want %v", text, pats, got, wantAll)
		}
	}
}

func TestSearchExactAcrossChunkBoundary(t *testing.T) {
	repo := t.TempDir()
	// The 64 KiB chunk boundary falls inside "あ"; the word spans it and
	// needs lower-casing.
	line := strings.Repeat("x", stopEvery-1) + "XあI" + strings.Repeat("y", 10)
	writeMem(t, repo, "topics/edge.md", "# edge\n"+line+"\n")
	for _, q := range []string{"xあi", "あi", "xあ", "yyyy", "x" + "あ"} {
		hits, err := SearchExact(context.Background(), repo, q, 5)
		if err != nil || len(hits) != 1 {
			t.Errorf("%q: hits=%d err=%v", q, len(hits), err)
		}
		ranked, err := Search(context.Background(), repo, q, SearchOptions{})
		if err != nil || len(ranked) != 1 {
			t.Errorf("ranked %q: hits=%d err=%v", q, len(ranked), err)
		}
	}
	if hits, _ := SearchExact(context.Background(), repo, "あx", 5); len(hits) != 0 {
		t.Errorf("false match: %v", hits)
	}
}
