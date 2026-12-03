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

type SimilarLine struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

type RememberResult struct {
	Action  string        `json:"action"`
	Entry   string        `json:"entry,omitempty"`
	Match   *RecallHit    `json:"match,omitempty"`
	Similar []SimilarLine `json:"similar,omitempty"`
}

type rememberCandidate struct {
	hit   RecallHit
	score float64
}

func rememberCandidates(repo, text string) ([]rememberCandidate, *RecallHit, error) {
	recalled, err := Recall(repo, text, RecallOptions{Limit: 30})
	if err != nil {
		return nil, nil, err
	}
	textNames, err := entityNames(text)
	if err != nil {
		return nil, nil, err
	}
	textWords, err := contentWordSetExcludingNames(text, textNames)
	if err != nil {
		return nil, nil, err
	}
	textNameSet := map[string]bool{}
	for _, name := range textNames {
		textNameSet[name] = true
	}
	var candidates []rememberCandidate
	var noop *RecallHit
	for _, hit := range recalled.Hits {
		hitNames, err := entityNames(factText(hit.Text))
		if err != nil {
			return nil, nil, err
		}
		shared := false
		for _, name := range hitNames {
			if textNameSet[name] {
				shared = true
				break
			}
		}
		if !shared {
			continue
		}
		hitWords, err := contentWordSetExcludingNames(hit.Text, hitNames)
		if err != nil {
			return nil, nil, err
		}
		score := jaccard(textWords, hitWords)
		if score >= 0.85 {
			copy := hit
			noop = &copy
			continue
		}
		if score >= 0.3 {
			candidates = append(candidates, rememberCandidate{hit: hit, score: score})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].hit.File != candidates[j].hit.File {
			return candidates[i].hit.File < candidates[j].hit.File
		}
		return candidates[i].hit.Line < candidates[j].hit.Line
	})
	if len(candidates) > 5 {
		candidates = candidates[:5]
	}
	return candidates, noop, nil
}

func Remember(repo, file, text, source, confidence string, when time.Time) (RememberResult, error) {
	if err := validateEntryText(text, source, confidence); err != nil {
		return RememberResult{}, err
	}
	target, err := resolveInside(repo, file)
	if err != nil {
		return RememberResult{}, err
	}
	if err := requireRegularFile(target, "memory file"); err != nil {
		if os.IsNotExist(err) {
			return RememberResult{}, fmt.Errorf("memory file does not exist: %s", file)
		}
		return RememberResult{}, err
	}
	candidates, noop, err := rememberCandidates(repo, text)
	if err != nil {
		return RememberResult{}, err
	}
	if noop != nil {
		return RememberResult{Action: "noop", Match: noop}, nil
	}
	similar := make([]SimilarLine, 0, len(candidates))
	for _, candidate := range candidates {
		similar = append(similar, SimilarLine{File: candidate.hit.File, Line: candidate.hit.Line, Text: candidate.hit.Text})
	}
	entry, err := Append(repo, file, text, source, confidence, when)
	if err != nil {
		return RememberResult{}, err
	}
	return RememberResult{Action: "add", Entry: entry, Similar: similar}, nil
}

type Ref struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Expect string `json:"expect"`
}

var (
	standardEntryPrefix = regexp.MustCompile(`^(-\s*\d{4}-\d{2}-\d{2}:\s*)`)
	plainBulletPrefix   = regexp.MustCompile(`^(\s*-\s+)`)
)

func markRetiredLine(line, marker string) (string, error) {
	if retiredMark.MatchString(line) {
		return line, nil
	}
	if loc := standardEntryPrefix.FindStringSubmatchIndex(line); loc != nil {
		return line[:loc[3]] + marker + line[loc[3]:], nil
	}
	if loc := plainBulletPrefix.FindStringSubmatchIndex(line); loc != nil {
		return line[:loc[3]] + marker + line[loc[3]:], nil
	}
	return "", errors.New("memory line is not a bullet")
}

func Supersede(repo string, refs []Ref, by string, when time.Time) ([]string, error) {
	out := make([]string, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	kind := "superseded"
	if by == "" {
		kind = "retracted"
	}
	marker := "[" + kind + " " + when.Format("2006-01-02") + "] "

	appendMemoryMu.Lock()
	lock, lockErr := acquireAppendLock(repo)
	if lockErr != nil && !errors.Is(lockErr, gitsafety.ErrLockUnsupported) {
		appendMemoryMu.Unlock()
		return nil, fmt.Errorf("memory supersede lock: %w", lockErr)
	}
	defer func() {
		if lock != nil {
			_ = lock.Release()
		}
		appendMemoryMu.Unlock()
	}()

	type fileState struct {
		path  string
		lines []string
		dirty bool
	}
	files := map[string]*fileState{}
	for i, ref := range refs {
		if ref.Expect == "" {
			return nil, fmt.Errorf("%s:%d expect is empty", ref.File, ref.Line)
		}
		if ref.Line < 1 {
			return nil, fmt.Errorf("%s:%d line must be positive", ref.File, ref.Line)
		}
		state := files[ref.File]
		if state == nil {
			target, err := resolveInside(repo, ref.File)
			if err != nil {
				return nil, err
			}
			if err := requireRegularFile(target, "memory file"); err != nil {
				return nil, err
			}
			raw, err := os.ReadFile(target)
			if err != nil {
				return nil, err
			}
			state = &fileState{path: target, lines: strings.Split(string(raw), "\n")}
			files[ref.File] = state
		}
		if ref.Line > len(state.lines) {
			return nil, fmt.Errorf("%s:%d is outside the file", ref.File, ref.Line)
		}
		original := state.lines[ref.Line-1]
		if !strings.Contains(original, ref.Expect) {
			return nil, fmt.Errorf("%s:%d does not contain expect", ref.File, ref.Line)
		}
		marked, err := markRetiredLine(original, marker)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", ref.File, ref.Line, err)
		}
		if err := rejectUnsafeMemoryText(marked); err != nil {
			return nil, err
		}
		if marked != original {
			state.lines[ref.Line-1] = marked
			state.dirty = true
		}
		out[i] = marked
	}
	for _, state := range files {
		if !state.dirty {
			continue
		}
		if err := atomicWrite(state.path, []byte(strings.Join(state.lines, "\n")), 0o600); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func parseFileLineRef(s string) (string, int, error) {
	idx := strings.LastIndex(s, ":")
	if idx <= 0 || idx == len(s)-1 {
		return "", 0, fmt.Errorf("reference must be file:line")
	}
	var line int
	if _, err := fmt.Sscanf(s[idx+1:], "%d", &line); err != nil {
		return "", 0, fmt.Errorf("reference line: %w", err)
	}
	return filepath.ToSlash(s[:idx]), line, nil
}
