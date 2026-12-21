package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/404-nan/lovemachine/internal/gitsafety"
)

// KeepMarker on a now.md heading line pins that section: compaction never
// moves lines out of it.
const KeepMarker = "<!-- keep -->"

var datedLine = regexp.MustCompile(`^- (\d{4})-(\d{2})-(\d{2})\b`)
var markerStart = regexp.MustCompile(`^<!-- [A-Za-z0-9_.-]+:start -->$`)
var markerEnd = regexp.MustCompile(`^<!-- [A-Za-z0-9_.-]+:end -->$`)

// CompactOptions controls Compact.
type CompactOptions struct {
	// MaxBytes is the context budget (the same value passed to Context/Hook).
	MaxBytes int
	// OlderThan, when > 0, also moves dated lines older than this many days
	// even if the budget already fits.
	OlderThan int
	// Now is the reference time for OlderThan (zero means time.Now()).
	Now time.Time
	// DryRun reports what would move without writing.
	DryRun bool
}

// CompactResult describes what Compact did.
type CompactResult struct {
	BytesBefore  int      `json:"bytes_before"`
	BytesAfter   int      `json:"bytes_after"`
	Moved        int      `json:"moved"`
	Deduped      int      `json:"deduped"`
	ArchiveFiles []string `json:"archive_files"`
}

type candidate struct {
	index int
	date  string // YYYY-MM-DD
}

// ContextBytes returns the untruncated size of the core/now context.
func ContextBytes(repo string) (int, error) {
	text, err := Context(repo, 0)
	if err != nil {
		return 0, err
	}
	return len(text), nil
}

// CheckBudget reports a problem when core.md+now.md would be truncated.
func CheckBudget(repo string, maxBytes int) []string {
	n, err := ContextBytes(repo)
	if err != nil {
		return []string{err.Error()}
	}
	if maxBytes > 0 && n > maxBytes {
		return []string{fmt.Sprintf("core.md+now.md context is %d bytes, over the %d byte budget (agents would see a truncated now.md); run `love memory compact`", n, maxBytes)}
	}
	return nil
}

// Compact keeps now.md inside the context budget without losing anything.
//
// Dated record lines ("- YYYY-MM-DD...") are moved, oldest first, from now.md
// to archive/now/YYYY-MM.md until core.md+now.md fits MaxBytes. Lines in
// sections whose heading carries KeepMarker, undated lines, and lines inside
// "<!-- name:start -->"..."<!-- name:end -->" blocks are never moved.
// Exact duplicate dated lines inside now.md are dropped (the first copy stays).
// Archives are written before now.md, so a crash can duplicate a line but
// never lose one.
func Compact(repo string, opts CompactOptions) (CompactResult, error) {
	var res CompactResult
	if opts.MaxBytes <= 0 {
		return res, errors.New("compact needs a positive byte budget")
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}

	appendMemoryMu.Lock()
	lock, lockErr := acquireAppendLock(repo)
	if lockErr != nil && !errors.Is(lockErr, gitsafety.ErrLockUnsupported) {
		appendMemoryMu.Unlock()
		return res, fmt.Errorf("memory compact lock: %w", lockErr)
	}
	defer func() {
		if lock != nil {
			_ = lock.Release()
		}
		appendMemoryMu.Unlock()
	}()

	core, err := readRequired(repo, "core.md")
	if err != nil {
		return res, fmt.Errorf("read core.md: %w", err)
	}
	nowPath := filepath.Join(repo, "now.md")
	if err := requireRegularFile(nowPath, "now.md"); err != nil {
		return res, err
	}
	raw, err := os.ReadFile(nowPath)
	if err != nil {
		return res, err
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")

	size := func(kept []bool) int {
		var b strings.Builder
		for i, l := range lines {
			if kept[i] {
				b.WriteString(l)
				b.WriteByte('\n')
			}
		}
		return len("===== core.md =====\n" + core + "\n\n===== now.md =====\n" + strings.TrimSpace(b.String()))
	}

	kept := make([]bool, len(lines))
	for i := range kept {
		kept[i] = true
	}

	// Find movable lines and drop exact duplicates.
	var cands []candidate
	seen := map[string]bool{}
	inKeep, inBlock := false, false
	for i, l := range lines {
		trimmed := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "#"):
			inKeep = strings.Contains(l, KeepMarker)
			continue
		case markerStart.MatchString(trimmed):
			inBlock = true
			continue
		case markerEnd.MatchString(trimmed):
			inBlock = false
			continue
		}
		m := datedLine.FindStringSubmatch(l)
		if m == nil || inBlock {
			continue
		}
		if seen[l] {
			kept[i] = false
			res.Deduped++
			continue
		}
		seen[l] = true
		if inKeep {
			continue
		}
		cands = append(cands, candidate{index: i, date: m[1] + "-" + m[2] + "-" + m[3]})
	}
	res.BytesBefore = size(allTrue(len(lines)))

	// Oldest date first; within a date, the line lower in the file first
	// (now.md lists newest on top).
	sort.SliceStable(cands, func(a, b int) bool {
		if cands[a].date != cands[b].date {
			return cands[a].date < cands[b].date
		}
		return cands[a].index > cands[b].index
	})

	cutoff := ""
	if opts.OlderThan > 0 {
		cutoff = opts.Now.AddDate(0, 0, -opts.OlderThan).Format("2006-01-02")
	}
	moved := map[string][]string{} // YYYY-MM -> lines
	for _, c := range cands {
		old := cutoff != "" && c.date < cutoff
		if !old && size(kept) <= opts.MaxBytes {
			continue
		}
		kept[c.index] = false
		moved[c.date[:7]] = append(moved[c.date[:7]], lines[c.index])
		res.Moved++
	}
	res.BytesAfter = size(kept)
	if res.BytesAfter > opts.MaxBytes {
		return res, fmt.Errorf("now.md still %d bytes over budget after moving every dated line; shorten pinned or undated sections", res.BytesAfter-opts.MaxBytes)
	}
	if res.Moved == 0 && res.Deduped == 0 {
		return res, nil
	}

	months := make([]string, 0, len(moved))
	for m := range moved {
		months = append(months, m)
	}
	sort.Strings(months)
	for _, month := range months {
		rel := "archive/now/" + month + ".md"
		res.ArchiveFiles = append(res.ArchiveFiles, rel)
		if opts.DryRun {
			continue
		}
		if err := appendArchive(repo, rel, month, moved[month]); err != nil {
			return res, err
		}
	}
	if opts.DryRun {
		return res, nil
	}
	var b strings.Builder
	for i, l := range lines {
		if kept[i] {
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	if err := atomicWrite(nowPath, []byte(b.String()), 0o600); err != nil {
		return res, fmt.Errorf("write now.md: %w", err)
	}
	return res, nil
}

func allTrue(n int) []bool {
	out := make([]bool, n)
	for i := range out {
		out[i] = true
	}
	return out
}

// appendArchive appends lines to an archive file, skipping lines it already
// holds (so a retried compaction never duplicates).
func appendArchive(repo, rel, month string, add []string) error {
	dir := filepath.Join(repo, "archive", "now")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	target, err := resolveInside(repo, rel)
	if err != nil {
		return err
	}
	content := ""
	if raw, err := os.ReadFile(target); err == nil {
		if err := requireRegularFile(target, rel); err != nil {
			return err
		}
		content = string(raw)
	} else if !os.IsNotExist(err) {
		return err
	} else {
		content = "# now archive " + month + "\n\nnow.md から移した記録。消さずにここへ残す。\n"
	}
	have := map[string]bool{}
	for _, l := range strings.Split(content, "\n") {
		have[l] = true
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	for _, l := range add {
		if have[l] {
			continue
		}
		have[l] = true
		content += l + "\n"
	}
	return atomicWrite(target, []byte(content), 0o600)
}
