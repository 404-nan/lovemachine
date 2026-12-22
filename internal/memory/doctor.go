package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	// DefaultDoctorBudget is the core.md+now.md budget agents read at start
	// (the gateway's love_enter uses the same 14,000 bytes).
	DefaultDoctorBudget = 14000
	// DefaultDoctorFileBytes is the size above which a top-level file is reported.
	DefaultDoctorFileBytes = 32 * 1024
)

// DoctorFinding is one problem found by Doctor. Severity "error" fails the
// run; "warn" only reports.
type DoctorFinding struct {
	Check    string `json:"check"` // layout, secret, budget, stale, bloat
	Severity string `json:"severity"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

// DoctorReport is the result of one Doctor run.
type DoctorReport struct {
	Repo         string          `json:"repo"`
	OK           bool            `json:"ok"`
	Errors       int             `json:"errors"`
	Warnings     int             `json:"warnings"`
	ContextBytes int             `json:"context_bytes"`
	Budget       int             `json:"budget"`
	Findings     []DoctorFinding `json:"findings"`
	Fixed        *CompactResult  `json:"fixed,omitempty"`
}

// DoctorOptions tune Doctor. Zero values mean the defaults above.
type DoctorOptions struct {
	Budget    int
	FileBytes int
	// Fix runs Compact with Budget when the context is over it.
	Fix bool
	// DryRun makes Fix report what compact would move without writing.
	DryRun bool
}

// staleWords are expressions that stop being true without anyone editing the
// line: relative dates and tentative states. facts.md should hold dated,
// settled facts.
var staleWords = []string{
	"今日", "昨日", "明日", "今週", "来週", "先週", "今月", "来月", "先月", "今年", "来年",
	"最近", "現在", "今は", "今のところ", "近日", "近いうち", "当面", "暫定", "予定", "検討中", "未定", "未確認",
}

var staleASCII = regexp.MustCompile(`(?i)\b(todo|tbd|fixme|currently|for now|recently|soon|today|yesterday|tomorrow|this week|next week)\b`)

var retiredMark = regexp.MustCompile(`\[(superseded|retracted)\b|^\s*[-*]\s+~~`)

// Doctor runs every memory health check in one pass: layout, secret scan,
// core.md+now.md start budget, stale expressions in facts.md, and oversized
// top-level files. It never writes unless opt.Fix is set and the context is
// over budget.
func Doctor(repo string, opt DoctorOptions) DoctorReport {
	if opt.Budget <= 0 {
		opt.Budget = DefaultDoctorBudget
	}
	if opt.FileBytes <= 0 {
		opt.FileBytes = DefaultDoctorFileBytes
	}
	rep := DoctorReport{Repo: repo, Budget: opt.Budget, Findings: []DoctorFinding{}}
	rep.Findings = append(rep.Findings, checkFindings(repo)...)

	n, err := ContextBytes(repo)
	if err == nil && n > opt.Budget && opt.Fix {
		res, cerr := Compact(repo, CompactOptions{MaxBytes: opt.Budget, DryRun: opt.DryRun})
		rep.Fixed = &res
		if cerr != nil {
			rep.Findings = append(rep.Findings, DoctorFinding{Check: "budget", Severity: "error", File: "now.md", Message: "compact: " + cerr.Error()})
		} else if !opt.DryRun {
			n, err = ContextBytes(repo)
		}
	}
	switch {
	case err != nil:
		rep.Findings = append(rep.Findings, DoctorFinding{Check: "budget", Severity: "error", Message: err.Error()})
	case n > opt.Budget:
		rep.Findings = append(rep.Findings, DoctorFinding{Check: "budget", Severity: "error", File: "now.md",
			Message: fmt.Sprintf("core.md+now.md is %d bytes, over the %d byte start budget (agents see a cut now.md); run `love memory compact --max-bytes %d` or `love memory doctor --fix`", n, opt.Budget, opt.Budget)})
	case n*10 > opt.Budget*9:
		rep.Findings = append(rep.Findings, DoctorFinding{Check: "budget", Severity: "warn", File: "now.md",
			Message: fmt.Sprintf("core.md+now.md is %d bytes, over 90%% of the %d byte start budget", n, opt.Budget)})
	}
	rep.ContextBytes = n

	rep.Findings = append(rep.Findings, staleFacts(repo)...)
	rep.Findings = append(rep.Findings, bloatedRootFiles(repo, opt.FileBytes)...)

	for _, f := range rep.Findings {
		if f.Severity == "error" {
			rep.Errors++
		} else {
			rep.Warnings++
		}
	}
	rep.OK = rep.Errors == 0
	return rep
}

func staleFacts(repo string) []DoctorFinding {
	raw, err := os.ReadFile(filepath.Join(repo, "facts.md"))
	if err != nil {
		return nil
	}
	var out []DoctorFinding
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		if retiredMark.MatchString(line) {
			out = append(out, DoctorFinding{Check: "stale", Severity: "warn", File: "facts.md", Line: i + 1,
				Message: "retired line (superseded/retracted/struck out) still in facts.md; move it to archive/"})
			continue
		}
		body := line
		if at := sourceStart(line); at >= 0 {
			body = line[:at]
		}
		var found []string
		for _, w := range staleWords {
			if strings.Contains(body, w) {
				found = append(found, w)
			}
		}
		for _, m := range staleASCII.FindAllString(body, -1) {
			found = append(found, strings.ToLower(m))
		}
		if len(found) > 0 {
			out = append(out, DoctorFinding{Check: "stale", Severity: "warn", File: "facts.md", Line: i + 1,
				Message: fmt.Sprintf("time-relative or tentative wording %q goes stale; write an absolute date or settle the fact", strings.Join(found, ", "))})
		}
	}
	return out
}

func bloatedRootFiles(repo string, limit int) []DoctorFinding {
	entries, err := os.ReadDir(repo)
	if err != nil {
		return nil
	}
	var out []DoctorFinding
	for _, e := range entries {
		if e.IsDir() || !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() <= int64(limit) {
			continue
		}
		out = append(out, DoctorFinding{Check: "bloat", Severity: "warn", File: e.Name(),
			Message: fmt.Sprintf("%d bytes, over %d; move old parts to topics/ or archive/ (memory_read returns 60000 bytes by default)", info.Size(), limit)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out
}
