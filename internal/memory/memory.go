// Package memory implements LoveMachine's portable core/topic memory files.
package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/404-nan/lovemachine/internal/gitsafety"
	"github.com/404-nan/lovemachine/internal/scan"
)

var confidences = map[string]bool{"low": true, "medium": true, "high": true}

var templates = map[string]string{
	"core.md": `# Shared agent memory core

This file is the short operating truth every agent reads first. Keep it small.
Record only durable decisions, corrections, and safety rules here.

## Rules

- Read core.md and now.md before work.
- Append durable facts to exactly one topic file using the standard line format.
- Do not write secrets, credentials, private personal data, or raw conversation logs.
- Do not claim unverified work is complete.
`,
	"now.md": `# Current state

- No project state has been recorded yet.
`,
	"README.md": `# LoveMachine shared memory

This directory is a portable memory repository for AI agents.

## Read every time

1. core.md — durable operating rules and decisions
2. now.md — current priorities and handoff state

## Settled facts

facts.md holds dated facts that stay true until replaced (where things run,
who owns what). ` + "`love memory search`" + ` ranks it first, then core.md, now.md,
other files, and archive/ last. ` + "`love memory doctor`" + ` warns about wording in
facts.md that goes stale on its own ("currently", "for now", "現在", "暫定").
Move replaced facts to archive/ instead of keeping them here.

## Topic map

| File | Use |
|---|---|
| facts.md | Settled, dated facts (searched first) |
| topics/decisions.md | Decisions and their rationale |
| topics/preferences.md | User or team preferences |
| topics/errors.md | Failures and prevention rules |

## Write format

Append one fact as one line:

` + "`- YYYY-MM-DD: fact [source: where verified; confidence: high|medium|low]`" + `

Use ` + "`love memory append`" + ` rather than editing by hand when possible. Never write secrets or private personal data.
`,
	"facts.md": `# Facts

Settled facts, one per line, each with its date and source. Searched first.

## Records
`,
	"topics/decisions.md": `# Decisions

## Records
`,
	"topics/preferences.md": `# Preferences

## Records
`,
	"topics/errors.md": `# Errors and prevention

## Records
`,
	"skills/memory-write/SKILL.md": `---
name: memory-write
description: Write one verified correction, decision, or prevention rule to shared memory.
---

# Memory write

1. Read core.md and now.md first.
2. Choose exactly one topic file.
3. Write one fact in this form:
   - YYYY-MM-DD: fact [source: where verified; confidence: high|medium|low]
4. Never write secrets, credentials, private personal data, or raw logs.
5. Do not write unverified completion claims.
`,
	"skills/worker-handoff/SKILL.md": `---
name: worker-handoff
description: Keep enough external progress state for another agent to resume interrupted work.
---

# Worker handoff

1. Before starting, write the request, completion criteria, and verification commands to a handoff file.
2. At every milestone append done / now / next / stuck.
3. At completion append DONE with the verification output.
4. A resuming agent must re-verify claimed evidence before trusting it.
`,
}

func initOrder() []string {
	keys := make([]string, 0, len(templates))
	for key := range templates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Init creates the portable memory layout. Existing files are never overwritten.
func Init(repo string) error {
	if repo == "" {
		return errors.New("memory repo path is empty")
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		return fmt.Errorf("create memory repo: %w", err)
	}
	for _, rel := range initOrder() {
		path := filepath.Join(repo, filepath.FromSlash(rel))
		if _, err := os.Stat(path); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat %s: %w", rel, err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("create parent for %s: %w", rel, err)
		}
		if err := os.WriteFile(path, []byte(templates[rel]), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", rel, err)
		}
	}
	return nil
}

func resolveInside(repo, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", errors.New("memory file must be a relative path")
	}
	clean := filepath.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("memory file escapes the repository")
	}
	if filepath.Ext(clean) != ".md" {
		return "", errors.New("memory file must be markdown")
	}
	root, err := filepath.Abs(repo)
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, clean)
	rootEval, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve memory repo: %w", err)
	}
	parentEval, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return "", fmt.Errorf("resolve memory parent: %w", err)
	}
	target = filepath.Join(parentEval, filepath.Base(target))
	relToRoot, err := filepath.Rel(rootEval, target)
	if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relToRoot) {
		return "", errors.New("memory file escapes the repository")
	}
	return target, nil
}

func requireRegularFile(path, label string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file", label)
	}
	return nil
}

var appendMemoryMu sync.Mutex

func appendLockStateDir() string {
	if v := os.Getenv("LOVEMACHINE_STATE_DIR"); v != "" {
		return v
	}
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "lovemachine")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".lovemachine"
	}
	return filepath.Join(home, ".local", "state", "lovemachine")
}

func acquireAppendLock(repo string) (*gitsafety.Lock, error) {
	root, err := filepath.Abs(repo)
	if err != nil {
		return nil, err
	}
	if evaluated, err := filepath.EvalSymlinks(root); err == nil {
		root = evaluated
	}
	sum := sha256.Sum256([]byte(root))
	name := "memory-append-" + hex.EncodeToString(sum[:])[:32]
	return gitsafety.AcquireLock(gitsafety.LockOptions{
		StateDir: appendLockStateDir(), Name: name, Mode: "exclusive", Timeout: 10 * time.Second,
		Owner:             gitsafety.Owner{Task: "memory-append", AIKind: "lovemachine", Host: "localhost"},
		HeartbeatInterval: time.Second,
	})
}

func validateEntryText(text, source, confidence string) error {
	cleanText := strings.Join(strings.Fields(text), " ")
	cleanSource := strings.Join(strings.Fields(source), " ")
	if cleanText == "" {
		return errors.New("memory content is empty")
	}
	if cleanSource == "" {
		return errors.New("memory source is empty")
	}
	if !confidences[confidence] {
		return errors.New("confidence must be low, medium, or high")
	}
	result := scan.Scan(cleanText + " " + cleanSource)
	for _, finding := range result.Findings {
		if finding.Type == "pii" || finding.Type == "secret" || finding.Severity == scan.SeverityHigh {
			return fmt.Errorf("memory entry contains %s/%s; write only a safe reference", finding.Type, finding.Name)
		}
	}
	return nil
}

// Append validates and atomically appends one standardized memory line.
func Append(repo, rel, text, source, confidence string, when time.Time) (string, error) {
	if err := validateEntryText(text, source, confidence); err != nil {
		return "", err
	}
	target, err := resolveInside(repo, rel)
	if err != nil {
		return "", err
	}
	if err := requireRegularFile(target, "memory file"); err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("memory file does not exist: %s", rel)
		}
		return "", err
	}
	cleanText := strings.Join(strings.Fields(text), " ")
	cleanSource := strings.Join(strings.Fields(source), " ")
	entry := fmt.Sprintf("- %s: %s [source: %s; confidence: %s]", when.Format("2006-01-02"), cleanText, cleanSource, confidence)

	appendMemoryMu.Lock()
	lock, lockErr := acquireAppendLock(repo)
	if lockErr != nil && !errors.Is(lockErr, gitsafety.ErrLockUnsupported) {
		appendMemoryMu.Unlock()
		return "", fmt.Errorf("memory append lock: %w", lockErr)
	}
	defer func() {
		if lock != nil {
			_ = lock.Release()
		}
		appendMemoryMu.Unlock()
	}()

	raw, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	content := string(raw)
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if !strings.Contains(content, "## Records") {
		content += "\n## Records\n"
	}
	content += entry + "\n"
	if err := atomicWrite(target, []byte(content), 0o600); err != nil {
		return "", err
	}
	return entry, nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lovemachine-memory-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func readRequired(repo, rel string) (string, error) {
	path := filepath.Join(repo, filepath.FromSlash(rel))
	if err := requireRegularFile(path, rel); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.ValidString(s[:maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

// Context returns the short core/now context every agent reads.
func Context(repo string, maxBytes int) (string, error) {
	var parts []string
	for _, rel := range []string{"core.md", "now.md"} {
		text, err := readRequired(repo, rel)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", rel, err)
		}
		parts = append(parts, "===== "+rel+" =====\n"+text)
	}
	out := strings.Join(parts, "\n\n")
	return truncateUTF8(out, maxBytes), nil
}

// HookOutput returns Claude-compatible SessionStart hook JSON containing core/now.
func HookOutput(repo string, maxBytes int) (string, error) {
	ctx, err := Context(repo, maxBytes)
	if err != nil {
		return "", err
	}
	payload := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "SessionStart",
			"additionalContext": "LoveMachine shared memory (read first; topic details live in README.md)\n\n" + ctx,
		},
		"systemMessage": fmt.Sprintf("lovemachine memory: files=core.md,now.md bytes=%d", len(ctx)),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// Check validates the memory layout and scans markdown files for secrets/PII.
func Check(repo string) []string {
	var problems []string
	for _, f := range checkFindings(repo) {
		problems = append(problems, f.Message)
	}
	return problems
}

// checkFindings is Check with each problem classified (layout or secret).
// Every finding is an error.
func checkFindings(repo string) []DoctorFinding {
	var out []DoctorFinding
	add := func(check, file, msg string) {
		out = append(out, DoctorFinding{Check: check, Severity: "error", File: file, Message: msg})
	}
	for _, rel := range []string{"core.md", "now.md", "README.md", "topics/decisions.md", "skills/memory-write/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(rel))); err != nil {
			add("layout", rel, "missing "+rel)
		}
	}
	_ = filepath.WalkDir(repo, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			add("layout", "", err.Error())
			return nil
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			return nil
		}
		rel, _ := filepath.Rel(repo, path)
		rel = filepath.ToSlash(rel)
		info, infoErr := entry.Info()
		if infoErr != nil {
			add("layout", rel, "stat "+path+": "+infoErr.Error())
			return nil
		}
		if !info.Mode().IsRegular() {
			add("layout", rel, rel+" is not a regular file")
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			add("layout", rel, "read "+path+": "+err.Error())
			return nil
		}
		result := scan.Scan(string(raw))
		seen := map[string]bool{}
		for _, finding := range result.Findings {
			// Stored notes are full of commit hashes and paths, so only definite
			// credential patterns fail the check; entropy guesses and example
			// emails are still refused at append time.
			if finding.Type == "secret" && finding.Severity == scan.SeverityHigh && !seen[finding.Name] && !slugOnly(string(raw), finding) {
				seen[finding.Name] = true
				add("secret", rel, fmt.Sprintf("%s contains %s/%s", rel, finding.Type, finding.Name))
			}
		}
		return nil
	})
	return out
}

var rawOpenAIKey = regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)

// slugOnly drops an openai_key hit when the raw file has no such key: the hit
// came from a normalized scan surface where prose and lower-case paths such as
// "...-task.md。12G..." join into one token. A raw match counts unless it
// is glued to a preceding lower-case letter and has no upper-case letter.
func slugOnly(raw string, f scan.Finding) bool {
	if f.Name != "openai_key" {
		return false
	}
	for _, loc := range rawOpenAIKey.FindAllStringIndex(raw, -1) {
		glued := loc[0] > 0 && raw[loc[0]-1] >= 'a' && raw[loc[0]-1] <= 'z'
		if !glued || strings.ToLower(raw[loc[0]:loc[1]]) != raw[loc[0]:loc[1]] {
			return false
		}
	}
	return true
}
