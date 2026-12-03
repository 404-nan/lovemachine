package memory

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ikawaha/kagome-dict/ipa"
	"github.com/ikawaha/kagome/v2/tokenizer"
	_ "modernc.org/sqlite"
)

// The recall index is a rebuildable cache next to the Markdown source of truth.
// It keeps text, content-word, and entity views of every memory line.
// Recall fuses the rankings (reciprocal rank fusion), nudges newer effective-date
// lines forward, retires explicitly marked lines, and fills the answer up to a
// character budget.

// RecallHit is one memory line returned by Recall.
type RecallHit struct {
	File  string  `json:"file"`
	Line  int     `json:"line"`
	Text  string  `json:"text"`
	Score float64 `json:"score"`
	Date  int     `json:"date,omitempty"`
	// Coverage is the share of the query's content words found in this line (0..1).
	Coverage     float64 `json:"coverage"`
	Retired      bool    `json:"retired,omitempty"`
	SupersededBy string  `json:"superseded_by,omitempty"`
}

// RecallResult is the answer to one recall query.
type RecallResult struct {
	Query string      `json:"query"`
	Hits  []RecallHit `json:"hits"`
	Chars int         `json:"chars"`
	// NotFound is true when no line matched; callers should answer "not in memory"
	// rather than guess.
	NotFound bool `json:"not_found"`
}

// IndexStats reports what an index refresh did.
type IndexStats struct {
	Files     int    `json:"files"`
	Reindexed int    `json:"reindexed"`
	Removed   int    `json:"removed"`
	Lines     int    `json:"lines"`
	Path      string `json:"path"`
}

const indexSchemaVersion = "2"

var (
	tokOnce sync.Once
	tok     *tokenizer.Tokenizer
	tokErr  error
)

func jaTokenizer() (*tokenizer.Tokenizer, error) {
	tokOnce.Do(func() {
		tok, tokErr = tokenizer.New(ipa.Dict(), tokenizer.OmitBosEos())
	})
	return tok, tokErr
}

var keepPOS = map[string]bool{"名詞": true, "動詞": true, "形容詞": true, "副詞": true, "接頭詞": true}
var dropSubPOS = map[string]bool{"非自立": true, "代名詞": true, "接尾": false}
var stopWords = map[string]bool{"する": true, "ある": true, "いる": true, "なる": true, "こと": true, "もの": true, "よう": true, "ため": true, "これ": true, "それ": true}

// contentWords splits text into lower-cased content-word base forms.
func contentWords(text string) ([]string, error) {
	t, err := jaTokenizer()
	if err != nil {
		return nil, err
	}
	if len(text) > 4000 {
		text = truncateUTF8(text, 4000)
	}
	var out []string
	for _, token := range t.Analyze(text, tokenizer.Search) {
		pos := token.POS()
		if len(pos) == 0 || !keepPOS[pos[0]] {
			continue
		}
		if len(pos) > 1 && dropSubPOS[pos[1]] {
			continue
		}
		w, ok := token.BaseForm()
		if !ok || w == "" || w == "*" {
			w = token.Surface
		}
		w = strings.ToLower(strings.TrimSpace(w))
		if w == "" || stopWords[w] || !hasWordRune(w) {
			continue
		}
		out = append(out, w)
	}
	return out, nil
}

func hasWordRune(s string) bool {
	for _, r := range s {
		if r > 0x7f || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') {
			return true
		}
	}
	return false
}

// DefaultIndexPath keeps the index outside the memory repository so it is never committed.
func DefaultIndexPath(repo string) string {
	abs, err := filepath.Abs(repo)
	if err != nil {
		abs = repo
	}
	sum := sha256.Sum256([]byte(abs))
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "lovemachine", "memory-index-"+hex.EncodeToString(sum[:6])+".db")
}

func openIndex(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`create table if not exists meta(k text primary key, v text)`); err != nil {
		db.Close()
		return nil, fmt.Errorf("index schema: %w", err)
	}
	var v string
	_ = db.QueryRow(`select v from meta where k='schema'`).Scan(&v)
	if v != indexSchemaVersion {
		for _, q := range []string{
			`drop table if exists t`,
			`drop table if exists s`,
			`drop table if exists ent`,
			`drop table if exists vec`,
			`drop table if exists lines`,
			`drop table if exists files`,
			`insert or replace into meta(k,v) values('schema','` + indexSchemaVersion + `')`,
		} {
			if _, err := db.Exec(q); err != nil {
				db.Close()
				return nil, err
			}
		}
	}
	stmts := []string{
		`create table if not exists files(path text primary key, mtime integer, size integer)`,
		`create table if not exists lines(id integer primary key, file text, line integer, text text, date integer, wdate integer)`,
		`create index if not exists lines_file on lines(file)`,
		`create virtual table if not exists t using fts5(body, tokenize='trigram')`,
		`create virtual table if not exists s using fts5(body, tokenize='unicode61')`,
		`create table if not exists ent(name text, id integer)`,
		`create index if not exists ent_name on ent(name)`,
		`create index if not exists ent_id on ent(id)`,
		`create table if not exists vec(id integer primary key, v blob)`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, fmt.Errorf("index schema: %w", err)
		}
	}
	return db, nil
}

var dateRe = regexp.MustCompile(`(20\d\d)[-/](\d{1,2})[-/](\d{1,2})`)

func lineDate(s string) int {
	best := 0
	for _, m := range dateRe.FindAllStringSubmatch(s, -1) {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if v := y*10000 + mo*100 + d; v > best {
			best = v
		}
	}
	return best
}

// RefreshIndex brings the index at indexPath up to date with repo, re-reading
// only files whose size or modification time changed.
func RefreshIndex(repo, indexPath string) (IndexStats, error) {
	if indexPath == "" {
		indexPath = DefaultIndexPath(repo)
	}
	st := IndexStats{Path: indexPath}
	db, err := openIndex(indexPath)
	if err != nil {
		return st, err
	}
	defer db.Close()
	return refresh(db, repo, st)
}

func refresh(db *sql.DB, repo string, st IndexStats) (IndexStats, error) {
	files, err := ListFiles(repo)
	if err != nil {
		return st, err
	}
	st.Files = len(files)
	known := map[string][2]int64{}
	rows, err := db.Query(`select path, mtime, size from files`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var p string
		var m, s int64
		if err := rows.Scan(&p, &m, &s); err != nil {
			rows.Close()
			return st, err
		}
		known[p] = [2]int64{m, s}
	}
	rows.Close()

	tx, err := db.Begin()
	if err != nil {
		return st, err
	}
	defer tx.Rollback()
	present := map[string]bool{}
	for _, rel := range files {
		present[rel] = true
		info, err := os.Stat(filepath.Join(repo, rel))
		if err != nil {
			return st, err
		}
		sig := [2]int64{info.ModTime().UnixNano(), info.Size()}
		if old, ok := known[rel]; ok && old == sig {
			continue
		}
		if err := dropFile(tx, rel); err != nil {
			return st, err
		}
		if err := addFile(tx, repo, rel); err != nil {
			return st, err
		}
		if _, err := tx.Exec(`insert or replace into files(path,mtime,size) values(?,?,?)`, rel, sig[0], sig[1]); err != nil {
			return st, err
		}
		st.Reindexed++
	}
	for rel := range known {
		if present[rel] {
			continue
		}
		if err := dropFile(tx, rel); err != nil {
			return st, err
		}
		if _, err := tx.Exec(`delete from files where path=?`, rel); err != nil {
			return st, err
		}
		st.Removed++
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	_ = db.QueryRow(`select count(*) from lines`).Scan(&st.Lines)
	return st, nil
}

func dropFile(tx *sql.Tx, rel string) error {
	for _, q := range []string{
		`delete from t where rowid in (select id from lines where file=?)`,
		`delete from s where rowid in (select id from lines where file=?)`,
		`delete from ent where id in (select id from lines where file=?)`,
		`delete from vec where id in (select id from lines where file=?)`,
		`delete from lines where file=?`,
	} {
		if _, err := tx.Exec(q, rel); err != nil {
			return err
		}
	}
	return nil
}

func addFile(tx *sql.Tx, repo, rel string) error {
	path := filepath.Join(repo, rel)
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	wdates := blameLineDates(repo, rel, len(lines))
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		if utf8.RuneCountInString(strings.TrimSpace(line)) < 3 {
			continue
		}
		wdate := wdates[i]
		writtenDate := lineDate(line)
		if wdate == 0 && writtenDate == 0 {
			wdate = dateInt(info.ModTime())
		}
		res, err := tx.Exec(`insert into lines(file,line,text,date,wdate) values(?,?,?,?,?)`, rel, i+1, line, writtenDate, wdate)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		words, err := contentWords(line)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`insert into t(rowid,body) values(?,?)`, id, line); err != nil {
			return err
		}
		if _, err := tx.Exec(`insert into s(rowid,body) values(?,?)`, id, strings.Join(words, " ")); err != nil {
			return err
		}
		names, err := entityNames(factText(line))
		if err != nil {
			return err
		}
		for _, name := range names {
			if _, err := tx.Exec(`insert into ent(name,id) values(?,?)`, name, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// RecallOptions tune Recall.
type RecallOptions struct {
	IndexPath string
	Budget    int // characters (runes) of line text to return; default 2000
	Limit     int // maximum lines; default 10
	// MinCoverage, when > 0, drops hits whose Coverage is below it, so a question
	// the memory cannot answer comes back NotFound instead of loosely related lines.
	MinCoverage float64
	Embedder    Embedder
}

type recallCandidate struct {
	id    int64
	score float64
	hit   RecallHit
	date  int
	names map[string]bool
	words map[string]bool
}

func effectiveLineDate(date, wdate int) int {
	if wdate > date {
		return wdate
	}
	return date
}

func lineEntityNames(db *sql.DB, id int64) (map[string]bool, error) {
	rows, err := db.Query(`select name from ent where id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

type entityLineScore struct {
	score float64
	date  int
}

func nameRank(db *sql.DB, query string) ([]int64, error) {
	qnames, err := entityNames(query)
	if err != nil {
		return nil, err
	}
	if len(qnames) == 0 {
		return nil, nil
	}
	var total int
	if err := db.QueryRow(`select count(*) from lines`).Scan(&total); err != nil {
		return nil, err
	}
	if total == 0 {
		return nil, nil
	}
	scores := map[int64]*entityLineScore{}
	for _, name := range qnames {
		var df int
		if err := db.QueryRow(`select count(distinct id) from ent where name=?`, name).Scan(&df); err != nil {
			return nil, err
		}
		if df == 0 || df*100 > total*8 {
			continue
		}
		rows, err := db.Query(`select ent.id, lines.date, lines.wdate from ent join lines on lines.id=ent.id where ent.name=?`, name)
		if err != nil {
			return nil, err
		}
		points := 1 + 1/float64(1+df)
		for rows.Next() {
			var id int64
			var date, wdate int
			if err := rows.Scan(&id, &date, &wdate); err != nil {
				rows.Close()
				return nil, err
			}
			cur := scores[id]
			if cur == nil {
				cur = &entityLineScore{}
				scores[id] = cur
			}
			cur.score += points
			cur.date = effectiveLineDate(date, wdate)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	ids := make([]int64, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := scores[ids[i]], scores[ids[j]]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.date != b.date {
			return a.date > b.date
		}
		return ids[i] < ids[j]
	})
	if len(ids) > 30 {
		ids = ids[:30]
	}
	return ids, nil
}

func entityDF(db *sql.DB, name string) (int, error) {
	var df int
	err := db.QueryRow(`select count(distinct id) from ent where name=?`, name).Scan(&df)
	return df, err
}

func sharedEntityNames(a, b map[string]bool) []string {
	var out []string
	for name := range a {
		if b[name] {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func sharedNameCountsForSupersede(db *sql.DB, shared []string, qnames map[string]bool, totalLines int) (bool, error) {
	if len(shared) == 0 {
		return false, nil
	}
	if len(qnames) > 0 {
		for _, name := range shared {
			if qnames[name] {
				return true, nil
			}
		}
		return false, nil
	}
	for _, name := range shared {
		df, err := entityDF(db, name)
		if err != nil {
			return false, err
		}
		if totalLines > 0 && df*100 <= totalLines {
			return true, nil
		}
	}
	return false, nil
}

type supersedeEdge struct {
	older int
	newer int
}

func applySupersedes(db *sql.DB, cands []recallCandidate, qnames map[string]bool, totalLines int) error {
	var edges []supersedeEdge
	for ai := range cands {
		for bi := range cands {
			if ai == bi {
				continue
			}
			a, b := cands[ai], cands[bi]
			if b.date <= a.date || daysApart(a.date, b.date) < 1 {
				continue
			}
			shared := sharedEntityNames(a.names, b.names)
			ok, err := sharedNameCountsForSupersede(db, shared, qnames, totalLines)
			if err != nil {
				return err
			}
			if !ok || jaccard(a.words, b.words) < 0.15 {
				continue
			}
			edges = append(edges, supersedeEdge{older: ai, newer: bi})
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		a, b := cands[edges[i].newer], cands[edges[j].newer]
		if a.date != b.date {
			return a.date < b.date
		}
		return a.id < b.id
	})
	best := map[int]int{}
	for _, edge := range edges {
		if cands[edge.older].score >= cands[edge.newer].score {
			cands[edge.newer].score = cands[edge.older].score + 0.000001
		}
		prev, ok := best[edge.older]
		if !ok || cands[edge.newer].date > cands[prev].date || cands[edge.newer].date == cands[prev].date && cands[edge.newer].score > cands[prev].score {
			best[edge.older] = edge.newer
		}
	}
	for older, newer := range best {
		cands[older].hit.SupersededBy = fmt.Sprintf("%s:%d", cands[newer].hit.File, cands[newer].hit.Line)
	}
	return nil
}

func quoteFTS(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// Recall returns the memory lines most relevant to query, within a character budget.
func Recall(repo, query string, opt RecallOptions) (RecallResult, error) {
	if opt.IndexPath == "" {
		opt.IndexPath = DefaultIndexPath(repo)
	}
	if opt.Budget <= 0 {
		opt.Budget = 2000
	}
	if opt.Limit <= 0 {
		opt.Limit = 10
	}
	out := RecallResult{Query: query, Hits: []RecallHit{}}
	db, err := openIndex(opt.IndexPath)
	if err != nil {
		return out, err
	}
	defer db.Close()
	if _, err := refresh(db, repo, IndexStats{}); err != nil {
		return out, err
	}

	trig, err := trigramRank(db, query)
	if err != nil {
		return out, err
	}
	word, err := wordRank(db, query)
	if err != nil {
		return out, err
	}
	name, err := nameRank(db, query)
	if err != nil {
		return out, err
	}
	embedder := opt.Embedder
	if embedder == nil {
		embedder = EmbedderFromEnv()
	}
	var vector []int64
	if embedder != nil {
		vector, err = vectorRank(db, embedder, query)
		if err != nil {
			return out, err
		}
	}
	qwords, err := contentWords(query)
	if err != nil {
		return out, err
	}
	qset := map[string]bool{}
	for _, w := range qwords {
		qset[w] = true
	}
	qnames, err := entityNames(query)
	if err != nil {
		return out, err
	}
	qnameSet := map[string]bool{}
	for _, w := range qnames {
		qnameSet[w] = true
	}
	fused := rrf(trig, word, name, vector)
	if len(fused) > 30 {
		fused = fused[:30]
	}
	cands := make([]recallCandidate, 0, len(fused))
	maxDate := 0
	for r, id := range fused {
		c := recallCandidate{id: id, score: 1.0 / float64(60+r+1)}
		var textDate, wdate int
		if err := db.QueryRow(`select file,line,text,date,wdate from lines where id=?`, id).Scan(&c.hit.File, &c.hit.Line, &c.hit.Text, &textDate, &wdate); err != nil {
			return out, err
		}
		c.date = effectiveLineDate(textDate, wdate)
		c.hit.Date = c.date
		c.hit.Retired = isRetiredLine(c.hit.Text)
		c.names, err = lineEntityNames(db, id)
		if err != nil {
			return out, err
		}
		nameList := make([]string, 0, len(c.names))
		for n := range c.names {
			nameList = append(nameList, n)
		}
		c.words, err = contentWordSetExcludingNames(c.hit.Text, nameList)
		if err != nil {
			return out, err
		}
		if c.date > maxDate {
			maxDate = c.date
		}
		cands = append(cands, c)
	}
	// Recency nudge: among dated lines, newer ones move forward a little.
	// A line a year older than the newest candidate gets no bonus.
	for i := range cands {
		if cands[i].date == 0 {
			continue
		}
		gap := float64(daysApart(maxDate, cands[i].date)) / 365
		if gap > 1 {
			gap = 1
		}
		cands[i].score += 0.004 * (1 - gap)
	}
	var totalLines int
	_ = db.QueryRow(`select count(*) from lines`).Scan(&totalLines)
	if err := applySupersedes(db, cands, qnameSet, totalLines); err != nil {
		return out, err
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].hit.Retired != cands[j].hit.Retired {
			return !cands[i].hit.Retired
		}
		return false
	})

	used := 0
	for _, c := range cands {
		if len(out.Hits) >= opt.Limit {
			break
		}
		text := truncateUTF8(c.hit.Text, 600)
		n := utf8.RuneCountInString(text)
		if used+n > opt.Budget && len(out.Hits) > 0 {
			break
		}
		c.hit.Text = text
		c.hit.Score = c.score
		c.hit.Coverage = coverage(db, c.id, qset)
		if opt.MinCoverage > 0 && c.hit.Coverage < opt.MinCoverage {
			continue
		}
		out.Hits = append(out.Hits, c.hit)
		used += n
	}
	out.Chars = used
	out.NotFound = len(out.Hits) == 0
	return out, nil
}

func coverage(db *sql.DB, id int64, qset map[string]bool) float64 {
	if len(qset) == 0 {
		return 0
	}
	var body string
	if err := db.QueryRow(`select body from s where rowid=?`, id).Scan(&body); err != nil {
		return 0
	}
	have := map[string]bool{}
	for _, w := range strings.Fields(body) {
		have[w] = true
	}
	n := 0
	for w := range qset {
		if have[w] {
			n++
		}
	}
	return float64(n) / float64(len(qset))
}

func trigramRank(db *sql.DB, query string) ([]int64, error) {
	score := map[int64]float64{}
	var long []string
	for _, term := range strings.Fields(query) {
		if utf8.RuneCountInString(term) >= 3 {
			long = append(long, quoteFTS(term))
			continue
		}
		rows, err := db.Query(`select id from lines where instr(lower(text), lower(?)) > 0 limit 400`, term)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			score[id] += 1
		}
		rows.Close()
	}
	if len(long) > 0 {
		rows, err := db.Query(`select rowid, bm25(t) from t where t match ? order by bm25(t) limit 200`, strings.Join(long, " OR "))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var b float64
			if err := rows.Scan(&id, &b); err != nil {
				rows.Close()
				return nil, err
			}
			score[id] -= b
		}
		rows.Close()
	}
	return topIDs(score, 30), nil
}

func wordRank(db *sql.DB, query string) ([]int64, error) {
	words, err := contentWords(query)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var terms []string
	for _, w := range words {
		if !seen[w] {
			seen[w] = true
			terms = append(terms, quoteFTS(w))
		}
	}
	if len(terms) == 0 {
		return nil, nil
	}
	rows, err := db.Query(`select rowid from s where s match ? order by bm25(s) limit 30`, strings.Join(terms, " OR "))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func topIDs(score map[int64]float64, k int) []int64 {
	ids := make([]int64, 0, len(score))
	for id := range score {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if score[ids[i]] != score[ids[j]] {
			return score[ids[i]] > score[ids[j]]
		}
		return ids[i] < ids[j]
	})
	if len(ids) > k {
		ids = ids[:k]
	}
	return ids
}

func rrf(lists ...[]int64) []int64 {
	score := map[int64]float64{}
	for _, list := range lists {
		for r, id := range list {
			score[id] += 1.0 / float64(60+r+1)
		}
	}
	return topIDs(score, 30)
}
