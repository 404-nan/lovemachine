package memory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Ranked search over the Markdown files, in memory, with no index and no
// dictionary. Every query reads the files again, so results never go stale.
//
// Terms: ASCII words (lower-cased, light suffix stemming) and character
// bigrams of every CJK run. Before splitting, text is folded so common
// spelling variants meet: full-width ASCII to half-width, hiragana to
// katakana, and the long-vowel mark "ー" dropped (サーバー = サーバ).
//
// A line matches "exact" when it contains every space-separated query word
// after that folding. This is a superset of the old substring search, so a
// query that found lines before finds at least those lines now. By default
// only exact lines are returned. With SearchOptions.Fuzzy, and only when no
// line matches exactly, search falls back to "fuzzy" lines that share enough
// of the query's terms (at least 40%).
//
// Ranking is BM25 over lines, times a file weight (facts.md > core.md >
// now.md > others; anything under archive/ is lowered), times a small bonus
// for heading lines and for lines under a heading that matches the query.

const (
	bm25K1 = 1.2
	// bm25B is lower than the usual 0.75: memory lines are short and a long
	// line is usually a fuller fact, not a padded one.
	bm25B = 0.5
	// fuzzyMinCoverage is the share of the query's terms a line must hold to
	// be returned as a fuzzy hit. Terms are counted, not weighted by rarity:
	// a phrasing nobody used (df = 0) would otherwise outweigh everything.
	fuzzyMinCoverage = 0.4
	snippetBefore    = 40
	snippetAfter     = 80
)

// fileWeight ranks the curated root files above everything else and pushes
// archived material down.
func fileWeight(rel string) float64 {
	w := 1.0
	switch rel {
	case "facts.md":
		w = 2.0
	case "core.md":
		w = 1.7
	case "now.md":
		w = 1.4
	}
	if rel == "archive" || strings.HasPrefix(rel, "archive/") || strings.Contains(rel, "/archive/") {
		w *= 0.5
	}
	return w
}

// foldRune maps one rune to its search form; 0 means drop it.
func foldRune(r rune) rune {
	if r < 0x80 {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}
	switch {
	case r >= 0xFF01 && r <= 0xFF5E: // full-width ASCII
		r -= 0xFEE0
	case r == 0x3000:
		return ' '
	case r >= 0x3041 && r <= 0x3096: // hiragana -> katakana
		return r + 0x60
	case r == 'ー' || r == 'ｰ' || r == '〜' || r == '～':
		return 0
	case r >= 0xFF66 && r <= 0xFF9D: // half-width katakana
		return halfKana[r-0xFF66]
	case r >= 0xFF61 && r <= 0xFF65: // half-width 。「」、・
		return halfPunct[r-0xFF61]
	}
	return unicode.ToLower(r)
}

var (
	halfKana  = []rune("ヲァィゥェォャュョッーアイウエオカキクケコサシスセソタチツテトナニヌネノハヒフヘホマミムメモヤユヨラリルレロワン")
	halfPunct = []rune("。「」、・")
)

// voiced applies a (semi-)voiced sound mark to a folded katakana rune, so
// half-width ｶﾞ and decomposed カ+゙ fold to ガ. ok is false when the mark
// does not combine with r.
func voiced(r rune, semi bool) (rune, bool) {
	switch {
	case semi && r >= 'ハ' && r <= 'ホ' && (r-'ハ')%3 == 0:
		return r + 2, true
	case semi:
		return r, false
	case r == 'ウ':
		return 'ヴ', true
	case r >= 'カ' && r <= 'ヂ' && (r-'カ')%2 == 0, r >= 'ツ' && r <= 'ド' && (r-'ツ')%2 == 0, r >= 'ハ' && r <= 'ホ' && (r-'ハ')%3 == 0:
		return r + 1, true
	}
	return r, false
}

// fold returns the folded runes of s and, for each, its rune index in s.
func fold(s string) ([]rune, []int) { return foldInto(nil, nil, s, nil) }

// foldInto is fold writing into the given buffers (reset first). It returns
// early (with a partial result) when st says to stop.
func foldInto(out []rune, pos []int, s string, st *stopper) ([]rune, []int) {
	out, pos = out[:0], pos[:0]
	i := 0
	for _, r := range s {
		if i&0xFFF == 0xFFF && st.step(0x1000) {
			return out, pos
		}
		if mark := r == 0xFF9E || r == 0x3099 || r == 0x309B; mark || r == 0xFF9F || r == 0x309A || r == 0x309C {
			if n := len(out); n > 0 {
				if v, ok := voiced(out[n-1], !mark); ok {
					out[n-1] = v
				}
			}
			i++
			continue
		}
		if f := foldRune(r); f != 0 {
			out = append(out, f)
			pos = append(pos, i)
		}
		i++
	}
	return out, pos
}

func isASCIIWord(r rune) bool {
	return r < 0x80 && (r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_')
}

func isCJK(r rune) bool {
	switch {
	case r < 0x3005:
		return false
	case r == 0x3005, r >= 0x3040 && r <= 0x30FF, r >= 0x3400 && r <= 0x4DBF, r >= 0x4E00 && r <= 0x9FFF, r >= 0xF900 && r <= 0xFAFF:
		return true
	case r >= 0x20000:
		return unicode.Is(unicode.Han, r)
	}
	return false
}

// sourceStart returns the byte offset of a trailing "[source: ...]" tag, or -1.
func sourceStart(line string) int {
	i := strings.LastIndex(line, "[source:")
	if i < 0 || !strings.HasSuffix(strings.TrimRight(line, " \t"), "]") || strings.Contains(line[i:], "\n") {
		return -1
	}
	return i
}

func stemASCII(w string) string {
	switch {
	case len(w) > 5 && strings.HasSuffix(w, "ing"):
		return w[:len(w)-3]
	case len(w) > 4 && strings.HasSuffix(w, "ed"):
		return w[:len(w)-2]
	case len(w) > 4 && strings.HasSuffix(w, "es"):
		return w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		return w[:len(w)-1]
	}
	return w
}

// term is one search term: an ASCII word, or a CJK bigram/unigram packed in k.
type term struct {
	w string
	k [2]rune
}

// tokenize calls emit for every term of folded text r with the folded index
// where it starts. Unigrams are regular terms only for one-rune CJK runs; when
// uni is set every CJK rune is also emitted as an extra (non-regular) unigram.
//
// When words is false, ASCII words are counted (emitted with an empty term)
// but not built, which saves an allocation per word when the query has none.
//
// It returns early when st says to stop.
func tokenize(r []rune, uni, words bool, st *stopper, emit func(t term, at int, regular bool)) {
	done := 0 // runes passed since the last stop check
	tick := func(n int) bool {
		if done += n; done < 0x1000 {
			return false
		}
		done = 0
		return st.step(0x1000)
	}
	for i := 0; i < len(r); {
		switch {
		case isASCIIWord(r[i]):
			j := i
			for j < len(r) && isASCIIWord(r[j]) {
				j++
			}
			if tick(j - i) {
				return
			}
			t := term{w: "\x00"}
			if words {
				t.w = stemASCII(string(r[i:j]))
			}
			emit(t, i, true)
			i = j
		case isCJK(r[i]):
			j := i
			for j < len(r) && isCJK(r[j]) {
				j++
			}
			if j-i == 1 {
				emit(term{k: [2]rune{r[i], 0}}, i, true)
			} else {
				for p := i; p+1 < j; p++ {
					if tick(1) {
						return
					}
					emit(term{k: [2]rune{r[p], r[p+1]}}, p, true)
				}
				if uni {
					for p := i; p < j; p++ {
						if tick(1) {
							return
						}
						emit(term{k: [2]rune{r[p], 0}}, p, false)
					}
				}
			}
			i = j
		default:
			if tick(1) {
				return
			}
			i++
		}
	}
}

type searchLine struct {
	file    string
	line    int
	text    string
	heading string
	tf      map[term]float64
	htf     map[term]bool
	dl      int
	exact   bool
	first   int // folded index of the earliest query-term hit, -1 if none
	at      int // rune index of that hit in text (for the snippet)
}

// MaxSearchQueryRunes bounds a ranked search query. Longer queries are
// refused (ErrQueryTooLong) so one call cannot tie up the server.
const MaxSearchQueryRunes = 1000

// ErrQueryTooLong is returned for a query over MaxSearchQueryRunes.
var ErrQueryTooLong = fmt.Errorf("search query is longer than %d characters", MaxSearchQueryRunes)

// SearchOptions tune Search.
type SearchOptions struct {
	Limit int // maximum hits; <= 0 means 30
	// Fuzzy returns close lines (match "fuzzy") when no line holds every
	// query word. Off by default, so callers only get lines that contain
	// what they asked for.
	Fuzzy bool
}

// Search returns memory lines ranked by relevance to query (see the comment
// at the top of this file). It stops early when ctx is cancelled.
func Search(ctx context.Context, repo, query string, opt SearchOptions) ([]SearchHit, error) {
	fields := strings.Fields(query)
	if len(fields) == 0 {
		return nil, errors.New("search query is empty")
	}
	if utf8.RuneCountInString(query) > MaxSearchQueryRunes {
		return nil, ErrQueryTooLong
	}
	limit := opt.Limit
	if limit <= 0 {
		limit = 30
	}
	var foldedFields [][]byte
	// Words that fold to nothing (only ー, 〜 and sound marks, which have no
	// case) are matched as plain substrings of the original line.
	var rawFields [][]byte
	for _, f := range fields {
		if r, _ := fold(f); len(r) > 0 {
			foldedFields = append(foldedFields, []byte(string(r)))
		} else {
			rawFields = append(rawFields, []byte(f))
		}
	}
	qset := map[term]bool{}
	// A bigram joining hiragana to kanji/katakana in the query is mostly a
	// particle or okurigana edge (動の, の段, 取り), so a different phrasing
	// of the same thing rarely shares it. It counts 0.3.
	qw := map[term]float64{}
	uni, words := false, false
	qr, qpos := fold(query)
	orig := []rune(query)
	isHira := func(at int) bool { r := orig[qpos[at]]; return r >= 0x3041 && r <= 0x309F }
	tokenize(qr, false, true, nil, func(t term, at int, _ bool) {
		qset[t] = true
		w := 1.0
		if t.w == "" && t.k[1] != 0 && isHira(at) != isHira(at+1) {
			w = 0.3
		}
		qw[t] = math.Max(qw[t], w)
		if t.w != "" {
			words = true
		} else if t.k[1] == 0 {
			uni = true
		}
	})

	files, err := ListFiles(repo)
	if err != nil {
		return nil, err
	}
	q := &searchQuery{fields: newMatcher(dedupe(foldedFields)), raw: newMatcher(dedupe(rawFields)), terms: qset, uni: uni, words: words}
	scans := make([]fileScan, len(files))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(runtime.GOMAXPROCS(0), len(files)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(files[i])))
				if err == nil {
					scans[i] = scanFile(ctx, files[i], string(raw), q)
				}
			}
		}()
	}
	for i := range files {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var (
		matched []*searchLine
		df      = map[term]int{}
		docs    int
		totalDL int
	)
	for _, fs := range scans {
		matched = append(matched, fs.matched...)
		for t, n := range fs.df {
			df[t] += n
		}
		docs += fs.docs
		totalDL += fs.totalDL
	}
	if len(matched) == 0 {
		return []SearchHit{}, nil
	}

	idf := map[term]float64{}
	var qweight float64
	for t := range qset {
		d := float64(df[t])
		idf[t] = qw[t] * math.Log(1+(float64(docs)-d+0.5)/(d+0.5))
		qweight += qw[t]
	}
	avgdl := float64(totalDL) / float64(docs)
	if avgdl == 0 {
		avgdl = 1
	}

	type scored struct {
		sl    *searchLine
		score float64
	}
	var exact, fuzzy []scored
	for _, sl := range matched {
		var bm, have, hhave float64
		for t, tf := range sl.tf {
			f := tf
			bm += idf[t] * f * (bm25K1 + 1) / (f + bm25K1*(1-bm25B+bm25B*float64(sl.dl)/avgdl))
			have += qw[t] * math.Min(1, tf)
		}
		for t := range sl.htf {
			if sl.tf[t] == 0 {
				hhave += qw[t]
			}
		}
		cov, hcov := 1.0, 0.0
		if qweight > 0 {
			cov = have / qweight
			hcov = hhave / qweight
		}
		if bm == 0 && sl.exact {
			bm = 0.01 // matched by folded substring only (e.g. a symbol)
		}
		score := bm * (0.25 + 0.75*math.Min(1, cov+0.5*hcov)) * fileWeight(sl.file)
		if strings.HasPrefix(sl.text, "#") {
			score *= 1.2
		} else {
			score *= 1 + 0.3*hcov
		}
		if sl.exact {
			exact = append(exact, scored{sl, score})
		} else if bm > 0 && cov+0.5*hcov >= fuzzyMinCoverage {
			fuzzy = append(fuzzy, scored{sl, score})
		}
	}
	list, kind := exact, "exact"
	if len(list) == 0 && opt.Fuzzy {
		list, kind = fuzzy, "fuzzy"
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		if list[i].sl.file != list[j].sl.file {
			return list[i].sl.file < list[j].sl.file
		}
		return list[i].sl.line < list[j].sl.line
	})
	if len(list) > limit {
		list = list[:limit]
	}
	hits := make([]SearchHit, 0, len(list))
	for _, s := range list {
		h := SearchHit{
			File:    s.sl.file,
			Line:    s.sl.line,
			Text:    truncateUTF8(s.sl.text, 600),
			Score:   math.Round(s.score*1000) / 1000,
			Match:   kind,
			Heading: s.sl.heading,
		}
		h.Snippet = snippet(s.sl.text, s.sl.at)
		hits = append(hits, h)
	}
	return hits, nil
}

type searchQuery struct {
	fields     *matcher // every folded query word, matched against the folded line
	raw        *matcher // query words that fold to nothing, against the line itself
	terms      map[term]bool
	uni, words bool
}

// fileScan is what one file contributes to a search: its matching lines and
// its share of the BM25 statistics.
type fileScan struct {
	matched       []*searchLine
	df            map[term]int
	docs, totalDL int
}

func scanFile(ctx context.Context, rel, text string, q *searchQuery) fileScan {
	fs := fileScan{df: map[term]int{}}
	qset, uni, words := q.terms, q.uni, q.words
	heading := ""
	var htf map[term]bool
	var r []rune
	var pos []int
	var fsc, rsc scratch
	// st checks ctx every 64 KiB of work, inside long lines too.
	st := newStopper(ctx)
	for i, line := range strings.Split(text, "\n") {
		if st.step(len(line) + 1) {
			return fileScan{}
		}
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		isHeading := strings.HasPrefix(line, "#")
		r, pos = foldInto(r, pos, line, st)
		sl := &searchLine{file: rel, line: i + 1, text: line, first: -1}
		// A term in the "[source: ...; confidence: ...]" tail counts a
		// quarter and the tail does not lengthen the line.
		meta := len(r)
		if m := sourceStart(line); m >= 0 {
			orig := utf8.RuneCountInString(line[:m])
			meta = sort.Search(len(pos), func(i int) bool { return pos[i] >= orig })
		}
		tokenize(r, uni, words, st, func(t term, at int, regular bool) {
			w := 1.0
			if at >= meta {
				w = 0.25
			} else if regular {
				sl.dl++
			}
			if !qset[t] {
				return
			}
			if sl.tf == nil {
				sl.tf = map[term]float64{}
			}
			sl.tf[t] += w
			if sl.first < 0 || at < sl.first {
				sl.first = at
			}
		})
		fs.docs++
		fs.totalDL += sl.dl
		if isHeading {
			heading = strings.TrimSpace(strings.TrimLeft(line, "#"))
			htf = nil
			for t := range sl.tf {
				if htf == nil {
					htf = map[term]bool{}
				}
				htf[t] = true
			}
		}
		if q.fields != nil || q.raw != nil {
			sl.exact = true
			if q.raw != nil {
				sl.exact = feedChunks(q.raw.start(&rsc), line, st, nil)
			}
			if sl.exact && q.fields != nil {
				at, all := q.fields.allRunes(r, &fsc, st)
				sl.exact = all
				if all && (sl.first < 0 || at < sl.first) {
					sl.first = at
				}
			}
		}
		if st.stopped {
			return fileScan{}
		}
		if sl.tf == nil && !sl.exact {
			continue
		}
		for t := range sl.tf {
			fs.df[t]++
		}
		if !isHeading {
			sl.heading = heading
			sl.htf = htf
		}
		if sl.first >= 0 && sl.first < len(pos) {
			sl.at = pos[sl.first]
		}
		fs.matched = append(fs.matched, sl)
	}
	return fs
}

// feedChunks feeds line to b in rune-aligned pieces of about 64 KiB, each
// passed through conv when it is set, checking st between pieces. It reports
// whether b saw every pattern.
func feedChunks(b *byteScan, line string, st *stopper, conv func(string) string) bool {
	for len(line) > 0 {
		n := min(len(line), stopEvery)
		// Back up to the start of a rune (at most UTFMax-1 bytes).
		for k := 0; k < utf8.UTFMax-1 && n < len(line) && n > 1 && !utf8.RuneStart(line[n]); k++ {
			n--
		}
		chunk := line[:n]
		line = line[n:]
		if conv != nil {
			chunk = conv(chunk)
		}
		if b.feed(chunk) {
			return true
		}
		if st.step(n) {
			return false
		}
	}
	return b.left == 0 // nil matcher or only empty patterns
}

// snippet cuts a window of the line around rune index at, or returns "" when
// the whole line is short enough to read as is.
func snippet(line string, at int) string {
	r := []rune(line)
	if len(r) <= snippetBefore+snippetAfter+40 {
		return ""
	}
	from := at - snippetBefore
	if from < 0 {
		from = 0
	}
	to := from + snippetBefore + snippetAfter
	if to > len(r) {
		to = len(r)
		from = max(0, to-snippetBefore-snippetAfter)
	}
	out := string(r[from:to])
	if from > 0 {
		out = "…" + out
	}
	if to < len(r) {
		out += "…"
	}
	return out
}

// SearchExact is the original search: lines containing every space-separated
// term as a case-insensitive substring, in file order.
func SearchExact(ctx context.Context, repo, query string, limit int) ([]SearchHit, error) {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return nil, errors.New("search query is empty")
	}
	if utf8.RuneCountInString(query) > MaxSearchQueryRunes {
		return nil, ErrQueryTooLong
	}
	pats := make([][]byte, len(terms))
	for i, t := range terms {
		pats[i] = []byte(t)
	}
	m := newMatcher(dedupe(pats))
	var sc scratch
	st := newStopper(ctx)
	if limit <= 0 {
		limit = 30
	}
	files, err := ListFiles(repo)
	if err != nil {
		return nil, err
	}
	var hits []SearchHit
	for _, rel := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if st.step(len(line) + 1) {
				return nil, ctx.Err()
			}
			// Lower-casing maps each rune on its own, so lowering the line
			// in rune-aligned chunks gives the same text as lowering it whole.
			ok := feedChunks(m.start(&sc), line, st, strings.ToLower)
			if st.stopped {
				return nil, ctx.Err()
			}
			if ok {
				hits = append(hits, SearchHit{File: rel, Line: i + 1, Text: truncateUTF8(line, 600)})
				if len(hits) >= limit {
					return hits, nil
				}
			}
		}
	}
	return hits, nil
}
