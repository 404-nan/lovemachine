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
// It keeps two full-text views of every memory line:
//   - t: SQLite FTS5 trigram over the raw line (exact substrings, any script)
//   - s: SQLite FTS5 unicode61 over Japanese content words (kagome, IPA dictionary)
// Recall fuses both rankings (reciprocal rank fusion), nudges newer dated lines
// forward, and fills the answer up to a character budget.

// RecallHit is one memory line returned by Recall.
type RecallHit struct {
	File  string  `json:"file"`
	Line  int     `json:"line"`
	Text  string  `json:"text"`
	Score float64 `json:"score"`
	// Coverage is the share of the query's content words found in this line (0..1).
	Coverage float64 `json:"coverage"`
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

const indexSchemaVersion = "1"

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
	stmts := []string{
		`create table if not exists meta(k text primary key, v text)`,
		`create table if not exists files(path text primary key, mtime integer, size integer)`,
		`create table if not exists lines(id integer primary key, file text, line integer, text text, date integer)`,
		`create index if not exists lines_file on lines(file)`,
		`create virtual table if not exists t using fts5(body, tokenize='trigram')`,
		`create virtual table if not exists s using fts5(body, tokenize='unicode61')`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, fmt.Errorf("index schema: %w", err)
		}
	}
	var v string
	_ = db.QueryRow(`select v from meta where k='schema'`).Scan(&v)
	if v != indexSchemaVersion {
		for _, q := range []string{`delete from files`, `delete from lines`, `delete from t`, `delete from s`,
			`insert or replace into meta(k,v) values('schema','` + indexSchemaVersion + `')`} {
			if _, err := db.Exec(q); err != nil {
				db.Close()
				return nil, err
			}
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
		`delete from lines where file=?`,
	} {
		if _, err := tx.Exec(q, rel); err != nil {
			return err
		}
	}
	return nil
}

func addFile(tx *sql.Tx, repo, rel string) error {
	data, err := os.ReadFile(filepath.Join(repo, rel))
	if err != nil {
		return err
	}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if utf8.RuneCountInString(strings.TrimSpace(line)) < 3 {
			continue
		}
		res, err := tx.Exec(`insert into lines(file,line,text,date) values(?,?,?,?)`, rel, i+1, line, lineDate(line))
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
	qwords, err := contentWords(query)
	if err != nil {
		return out, err
	}
	qset := map[string]bool{}
	for _, w := range qwords {
		qset[w] = true
	}
	fused := rrf(trig, word)
	if len(fused) > 30 {
		fused = fused[:30]
	}
	type cand struct {
		id    int64
		score float64
		hit   RecallHit
		date  int
	}
	cands := make([]cand, 0, len(fused))
	maxDate := 0
	for r, id := range fused {
		var c cand
		c.id = id
		c.score = 1.0 / float64(60+r+1)
		if err := db.QueryRow(`select file,line,text,date from lines where id=?`, id).Scan(&c.hit.File, &c.hit.Line, &c.hit.Text, &c.date); err != nil {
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
		gap := float64(maxDate-cands[i].date) / 10000 * 12
		if gap > 1 {
			gap = 1
		}
		cands[i].score += 0.004 * (1 - gap)
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })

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
