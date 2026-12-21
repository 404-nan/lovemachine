package memory

import (
	"errors"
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
// query that found lines before finds at least those lines now. Only when no
// line matches exactly does search fall back to "fuzzy" lines that share
// enough of the query's terms (at least 40%).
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
	}
	return unicode.ToLower(r)
}

// fold returns the folded runes of s and, for each, its rune index in s.
func fold(s string) ([]rune, []int) { return foldInto(nil, nil, s) }

// foldInto is fold writing into the given buffers (reset first).
func foldInto(out []rune, pos []int, s string) ([]rune, []int) {
	out, pos = out[:0], pos[:0]
	i := 0
	for _, r := range s {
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

// indexRunes is strings.Index over rune slices, returning a rune index.
func indexRunes(hay, needle []rune) int {
	if len(needle) == 0 {
		return 0
	}
outer:
	for i := 0; i+len(needle) <= len(hay); i++ {
		if hay[i] != needle[0] {
			continue
		}
		for j := 1; j < len(needle); j++ {
			if hay[i+j] != needle[j] {
				continue outer
			}
		}
		return i
	}
	return -1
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
func tokenize(r []rune, uni, words bool, emit func(t term, at int, regular bool)) {
	for i := 0; i < len(r); {
		switch {
		case isASCIIWord(r[i]):
			j := i
			for j < len(r) && isASCIIWord(r[j]) {
				j++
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
					emit(term{k: [2]rune{r[p], r[p+1]}}, p, true)
				}
				if uni {
					for p := i; p < j; p++ {
						emit(term{k: [2]rune{r[p], 0}}, p, false)
					}
				}
			}
			i = j
		default:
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
	pos     []int
}

// Search returns memory lines ranked by relevance to query (see the comment
// at the top of this file). limit <= 0 means 30.
func Search(repo, query string, limit int) ([]SearchHit, error) {
	fields := strings.Fields(query)
	if len(fields) == 0 {
		return nil, errors.New("search query is empty")
	}
	if limit <= 0 {
		limit = 30
	}
	var foldedFields [][]rune
	var rawFields []string // words that fold to nothing (e.g. "ー"): plain substring
	for _, f := range fields {
		if r, _ := fold(f); len(r) > 0 {
			foldedFields = append(foldedFields, r)
		} else {
			rawFields = append(rawFields, strings.ToLower(f))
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
	tokenize(qr, false, true, func(t term, at int, _ bool) {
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
	q := &searchQuery{fields: foldedFields, raw: rawFields, terms: qset, uni: uni, words: words}
	scans := make([]fileScan, len(files))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(runtime.GOMAXPROCS(0), len(files)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				raw, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(files[i])))
				if err == nil {
					scans[i] = scanFile(files[i], string(raw), q)
				}
			}
		}()
	}
	for i := range files {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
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
	if len(list) == 0 {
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
		start := 0
		if s.sl.first >= 0 && s.sl.first < len(s.sl.pos) {
			start = s.sl.pos[s.sl.first]
		}
		h.Snippet = snippet(s.sl.text, start)
		hits = append(hits, h)
	}
	return hits, nil
}

type searchQuery struct {
	fields     [][]rune
	raw        []string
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

func scanFile(rel, text string, q *searchQuery) fileScan {
	fs := fileScan{df: map[term]int{}}
	foldedFields, qset, uni, words := q.fields, q.terms, q.uni, q.words
	heading := ""
	var htf map[term]bool
	var r []rune
	var pos []int
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		isHeading := strings.HasPrefix(line, "#")
		r, pos = foldInto(r, pos, line)
		sl := &searchLine{file: rel, line: i + 1, text: line, first: -1}
		// A term in the "[source: ...; confidence: ...]" tail counts a
		// quarter and the tail does not lengthen the line.
		meta := len(r)
		if m := sourceStart(line); m >= 0 {
			orig := utf8.RuneCountInString(line[:m])
			meta = sort.Search(len(pos), func(i int) bool { return pos[i] >= orig })
		}
		tokenize(r, uni, words, func(t term, at int, regular bool) {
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
		if len(foldedFields)+len(q.raw) > 0 {
			sl.exact = true
			for _, f := range q.raw {
				if !strings.Contains(strings.ToLower(line), f) {
					sl.exact = false
				}
			}
			for _, f := range foldedFields {
				if !sl.exact {
					break
				}
				at := indexRunes(r, f)
				if at < 0 {
					sl.exact = false
					break
				}
				if sl.first < 0 || at < sl.first {
					sl.first = at
				}
			}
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
		sl.pos = append([]int(nil), pos...)
		fs.matched = append(fs.matched, sl)
	}
	return fs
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
func SearchExact(repo, query string, limit int) ([]SearchHit, error) {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return nil, errors.New("search query is empty")
	}
	if limit <= 0 {
		limit = 30
	}
	files, err := ListFiles(repo)
	if err != nil {
		return nil, err
	}
	var hits []SearchHit
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(raw), "\n") {
			lower := strings.ToLower(line)
			ok := true
			for _, t := range terms {
				if !strings.Contains(lower, t) {
					ok = false
					break
				}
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
