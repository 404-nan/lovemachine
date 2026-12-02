package memory

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/404-nan/lovemachine/internal/gitsafety"
)

var (
	entryRe      = regexp.MustCompile(`^-\s*(\d{4}-\d{2}-\d{2}):\s*(.+?)\s*\[([^\]]+)\]\s*$`)
	sourceRe     = regexp.MustCompile(`(?:^|;)\s*source:\s*([^;]+)`)
	confidenceRe = regexp.MustCompile(`(?:^|;)\s*confidence:\s*(low|medium|high)`)
	spaceRe      = regexp.MustCompile(`\s+`)
	sourceSplit  = regexp.MustCompile(`\s+/\s+`)
	rankOf       = map[string]int{"": 0, "low": 1, "medium": 2, "high": 3}
)

type entry struct {
	date, fact, source, confidence string
}

func parseEntry(line string) (entry, bool) {
	m := entryRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return entry{}, false
	}
	s := sourceRe.FindStringSubmatch(m[3])
	if s == nil {
		return entry{}, false
	}
	e := entry{date: m[1], fact: strings.TrimSpace(m[2]), source: strings.TrimSpace(s[1])}
	if c := confidenceRe.FindStringSubmatch(m[3]); c != nil {
		e.confidence = c[1]
	}
	return e, true
}

func (e entry) render() string {
	c := e.confidence
	if c == "" {
		c = "medium"
	}
	return "- " + e.date + ": " + e.fact + " [source: " + e.source + "; confidence: " + c + "]"
}

func factKey(fact string) string {
	return strings.TrimRight(spaceRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(fact)), " "), "。. ")
}

func mergeEntries(a, b entry) entry {
	var sources []string
	seen := map[string]bool{}
	for _, v := range []string{a.source, b.source} {
		for _, part := range sourceSplit.Split(v, -1) {
			part = strings.TrimSpace(part)
			if part != "" && !seen[part] {
				seen[part] = true
				sources = append(sources, part)
			}
		}
	}
	out := a
	if rankOf[b.confidence] > rankOf[a.confidence] {
		out.confidence = b.confidence
	}
	if len(b.fact) > len(a.fact) {
		out.fact = b.fact
	}
	if b.date > a.date {
		out.date = b.date
	}
	out.source = strings.Join(sources, " / ")
	return out
}

// ConsolidateStats counts what ConsolidateText changed.
type ConsolidateStats struct {
	ExactDuplicates int
	MergedEntries   int
}

// ConsolidateText removes exact duplicate top-level bullets and merges
// standard entries that state the same fact, keeping every source.
func ConsolidateText(text string) (string, ConsolidateStats) {
	var st ConsolidateStats
	lines := strings.Split(text, "\n")
	trailing := strings.HasSuffix(text, "\n")
	if trailing {
		lines = lines[:len(lines)-1]
	}
	out := make([]string, 0, len(lines))
	exact := map[string]bool{}
	byFact := map[string]int{}
	facts := map[int]entry{}
	inBlock := false
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if markerStart.MatchString(t) {
			inBlock = true
		} else if markerEnd.MatchString(t) {
			inBlock = false
		}
		if inBlock || !strings.HasPrefix(line, "-") {
			out = append(out, line)
			continue
		}
		norm := spaceRe.ReplaceAllString(t, " ")
		if exact[norm] {
			st.ExactDuplicates++
			continue
		}
		exact[norm] = true
		e, ok := parseEntry(t)
		if !ok {
			out = append(out, line)
			continue
		}
		key := factKey(e.fact)
		if idx, dup := byFact[key]; dup {
			merged := mergeEntries(facts[idx], e)
			facts[idx] = merged
			out[idx] = merged.render()
			st.MergedEntries++
			continue
		}
		byFact[key] = len(out)
		facts[len(out)] = e
		out = append(out, line)
	}
	res := strings.Join(out, "\n")
	if trailing {
		res += "\n"
	}
	return res, st
}

// ConsolidateFiles lists the record files the nightly consolidation touches:
// top-level *.md plus topics/*.md (books, handovers, skills and archives are left alone).
func ConsolidateFiles(repo string) ([]string, error) {
	var out []string
	for _, pattern := range []string{"*.md", "topics/*.md"} {
		matches, err := filepath.Glob(filepath.Join(repo, filepath.FromSlash(pattern)))
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			info, err := os.Lstat(m)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			rel, _ := filepath.Rel(repo, m)
			out = append(out, filepath.ToSlash(rel))
		}
	}
	prio := func(rel string) int {
		switch rel {
		case "core.md":
			return 0
		case "now.md":
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool {
		if prio(out[i]) != prio(out[j]) {
			return prio(out[i]) < prio(out[j])
		}
		return out[i] < out[j]
	})
	return out, nil
}

// Consolidate runs ConsolidateText on every record file and then removes a
// standard entry that already appears, word for word, in a higher-priority file
// (core.md, then now.md, then the rest by name). Returns per-run totals.
func Consolidate(repo string, dryRun bool) (ConsolidateStats, int, error) {
	var total ConsolidateStats
	crossRemoved := 0
	appendMemoryMu.Lock()
	lock, lockErr := acquireAppendLock(repo)
	if lockErr != nil && !errors.Is(lockErr, gitsafety.ErrLockUnsupported) {
		appendMemoryMu.Unlock()
		return total, 0, lockErr
	}
	defer func() {
		if lock != nil {
			_ = lock.Release()
		}
		appendMemoryMu.Unlock()
	}()
	files, err := ConsolidateFiles(repo)
	if err != nil {
		return total, 0, err
	}
	seen := map[string]bool{}
	for _, rel := range files {
		path := filepath.Join(repo, filepath.FromSlash(rel))
		raw, err := os.ReadFile(path)
		if err != nil {
			return total, crossRemoved, err
		}
		text, st := ConsolidateText(string(raw))
		total.ExactDuplicates += st.ExactDuplicates
		total.MergedEntries += st.MergedEntries
		lines := strings.Split(text, "\n")
		kept := lines[:0]
		for _, l := range lines {
			if _, ok := parseEntry(l); ok {
				key := spaceRe.ReplaceAllString(strings.TrimSpace(l), " ")
				if seen[key] {
					crossRemoved++
					continue
				}
				seen[key] = true
			}
			kept = append(kept, l)
		}
		text = strings.Join(kept, "\n")
		if text != string(raw) && !dryRun {
			if err := atomicWrite(path, []byte(text), 0o600); err != nil {
				return total, crossRemoved, err
			}
		}
	}
	return total, crossRemoved, nil
}
