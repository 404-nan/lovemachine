// love is the LoveMachine local memory, worklog, and agent-coordination binary.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/404-nan/lovemachine/internal/gateway"
	"github.com/404-nan/lovemachine/internal/gitsafety"
	"github.com/404-nan/lovemachine/internal/mcpconfig"
	"github.com/404-nan/lovemachine/internal/memfacade"
	"github.com/404-nan/lovemachine/internal/memory"
	"github.com/404-nan/lovemachine/internal/projector"
	"github.com/404-nan/lovemachine/internal/servecmd"
)

const usage = `love - LoveMachine local agent memory and coordination

usage: love <command> [flags]

commands:
  serve          local stdio MCP server (worklog + memory + git claims)
  init           create a portable shared-memory repository
  memory         memory commands: append remember supersede related context hook check compact index recall
  sync-mcp       write MCP client config for Claude Code, Codex, Gemini, and Devin CLI
  git            coordination commands: lock claim release heartbeat claims
  projector      build external-memory projection.json
  memory-facade  read-only memory projection server (localhost only)
  gateway        one remote MCP entry for any AI: serve (OAuth or token) and card
  help           show this message
`

func normalizeFlagOrder(args []string, valued map[string]bool) []string {
	flags := make([]string, 0, len(args))
	positionals := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
			name := strings.TrimLeft(strings.SplitN(arg, "=", 2)[0], "-")
			if valued[name] && !strings.Contains(arg, "=") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	return append(flags, positionals...)
}

func hostname() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "localhost"
	}
	return strings.Split(host, ".")[0]
}

func defaultMemoryRepo() string {
	if v := os.Getenv("LOVEMACHINE_MEMORY_REPO"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "lovemachine-memory"
	}
	return filepath.Join(home, "lovemachine-memory")
}

func defaultStateDir() string {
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

func runInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", defaultMemoryRepo(), "memory repository path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := memory.Init(*repo); err != nil {
		fmt.Fprintf(stderr, "init: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "initialized %s\n", *repo)
	return 0
}

func parseMemoryRef(s string) (string, int, error) {
	idx := strings.LastIndex(s, ":")
	if idx <= 0 || idx == len(s)-1 {
		return "", 0, fmt.Errorf("reference must be file:line")
	}
	line, err := strconv.Atoi(s[idx+1:])
	if err != nil || line < 1 {
		return "", 0, fmt.Errorf("reference line must be a positive integer")
	}
	return filepath.ToSlash(s[:idx]), line, nil
}

func runMemory(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "memory command required: append remember supersede related context hook check compact index recall")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("memory "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", defaultMemoryRepo(), "memory repository path")
	maxBytes := fs.Int("max-bytes", 12000, "maximum context bytes")
	source := fs.String("source", "", "where the memory fact was verified")
	confidence := fs.String("confidence", "medium", "low, medium, or high")
	olderThan := fs.Int("older-than", 0, "compact: also archive dated now.md lines older than N days")
	dryRun := fs.Bool("dry-run", false, "compact: report without writing")
	merge := fs.Bool("merge", false, "compact: also merge duplicate records across core/now/top-level/topic files")
	indexPath := fs.String("index", "", "index/recall: index database path (default: user cache dir)")
	budget := fs.Int("budget", 2000, "recall: maximum characters of memory lines to return")
	limit := fs.Int("limit", 10, "recall: maximum lines to return")
	minCov := fs.Float64("min-coverage", 0, "recall: drop lines sharing less than this share of the query's words (0 = off)")
	asJSON := fs.Bool("json", false, "index/recall/remember/supersede/related: print JSON")
	expect := fs.String("expect", "", "supersede: text expected on the target line")
	by := fs.String("by", "", "supersede: replacement file:line (empty means retracted)")
	valued := map[string]bool{"repo": true, "max-bytes": true, "source": true, "confidence": true, "older-than": true, "index": true, "budget": true, "limit": true, "min-coverage": true, "expect": true, "by": true}
	if err := fs.Parse(normalizeFlagOrder(args[1:], valued)); err != nil {
		return 2
	}
	switch sub {
	case "append":
		if fs.NArg() != 2 {
			fmt.Fprintln(stderr, "usage: love memory append <file.md> <text> --source <source> [--confidence high]")
			return 2
		}
		entry, err := memory.Append(*repo, fs.Arg(0), fs.Arg(1), *source, *confidence, time.Now())
		if err != nil {
			fmt.Fprintf(stderr, "memory append: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, entry)
		return 0
	case "remember":
		if fs.NArg() != 2 {
			fmt.Fprintln(stderr, "usage: love memory remember <file.md> <text> --source <source> [--confidence high] [--json]")
			return 2
		}
		res, err := memory.Remember(*repo, fs.Arg(0), fs.Arg(1), *source, *confidence, time.Now())
		if err != nil {
			fmt.Fprintf(stderr, "memory remember: %v\n", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(res)
			return 0
		}
		fmt.Fprintf(stdout, "action: %s\n", res.Action)
		if res.Entry != "" {
			fmt.Fprintln(stdout, res.Entry)
		}
		if res.Match != nil {
			fmt.Fprintf(stdout, "match: %s:%d: %s\n", res.Match.File, res.Match.Line, res.Match.Text)
		}
		for _, similar := range res.Similar {
			fmt.Fprintf(stdout, "similar: %s:%d: %s\n", similar.File, similar.Line, similar.Text)
		}
		return 0
	case "supersede":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "usage: love memory supersede <file:line> --expect <text> [--by <file:line>] [--json]")
			return 2
		}
		file, line, err := parseMemoryRef(fs.Arg(0))
		if err != nil {
			fmt.Fprintf(stderr, "memory supersede: %v\n", err)
			return 2
		}
		changed, err := memory.Supersede(*repo, []memory.Ref{{File: file, Line: line, Expect: *expect}}, *by, time.Now())
		if err != nil {
			fmt.Fprintf(stderr, "memory supersede: %v\n", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(map[string]any{"changed": changed})
			return 0
		}
		for _, line := range changed {
			fmt.Fprintln(stdout, line)
		}
		return 0
	case "related":
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "usage: love memory related <name> [--limit 20] [--json]")
			return 2
		}
		relatedLimit := 20
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "limit" {
				relatedLimit = *limit
			}
		})
		res, err := memory.Related(*repo, fs.Arg(0), memory.RelatedOptions{IndexPath: *indexPath, Limit: relatedLimit})
		if err != nil {
			fmt.Fprintf(stderr, "memory related: %v\n", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(res)
			return 0
		}
		if res.NotFound {
			fmt.Fprintln(stdout, "(not in memory)")
			return 0
		}
		for _, line := range res.Lines {
			fmt.Fprintf(stdout, "%s:%d: %s\n", line.File, line.Line, line.Text)
		}
		if len(res.Neighbors) != 0 {
			fmt.Fprintln(stdout, "neighbors:")
			for _, neighbor := range res.Neighbors {
				fmt.Fprintf(stdout, "- %s (%d)\n", neighbor.Name, neighbor.Count)
			}
		}
		return 0
	case "context":
		text, err := memory.Context(*repo, *maxBytes)
		if err != nil {
			fmt.Fprintf(stderr, "memory context: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, text)
		return 0
	case "hook":
		text, err := memory.HookOutput(*repo, *maxBytes)
		if err != nil {
			fmt.Fprintf(stderr, "memory hook: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, text)
		return 0
	case "check":
		problems := append(memory.Check(*repo), memory.CheckBudget(*repo, *maxBytes)...)
		if len(problems) != 0 {
			for _, problem := range problems {
				fmt.Fprintln(stderr, "ERROR: "+problem)
			}
			return 1
		}
		fmt.Fprintf(stdout, "memory check ok: %s\n", *repo)
		return 0
	case "compact":
		if *merge {
			st, cross, err := memory.Consolidate(*repo, *dryRun)
			if err != nil {
				fmt.Fprintf(stderr, "memory consolidate: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "memory consolidate: exact %d, merged %d, cross-file %d\n", st.ExactDuplicates, st.MergedEntries, cross)
		}
		res, err := memory.Compact(*repo, memory.CompactOptions{MaxBytes: *maxBytes, OlderThan: *olderThan, DryRun: *dryRun})
		if err != nil {
			fmt.Fprintf(stderr, "memory compact: %v\n", err)
			return 1
		}
		verb := "moved"
		if *dryRun {
			verb = "would move"
		}
		fmt.Fprintf(stdout, "memory compact: %s %d line(s), deduped %d, context %d -> %d bytes (budget %d) %s\n",
			verb, res.Moved, res.Deduped, res.BytesBefore, res.BytesAfter, *maxBytes, strings.Join(res.ArchiveFiles, ","))
		return 0
	case "index":
		st, err := memory.RefreshIndex(*repo, *indexPath)
		if err != nil {
			fmt.Fprintf(stderr, "memory index: %v\n", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(st)
			return 0
		}
		fmt.Fprintf(stdout, "memory index: %d file(s), reindexed %d, removed %d, %d line(s) -> %s\n", st.Files, st.Reindexed, st.Removed, st.Lines, st.Path)
		return 0
	case "recall":
		if fs.NArg() == 0 {
			fmt.Fprintln(stderr, "usage: love memory recall <query> [--budget 2000] [--limit 10] [--json]")
			return 2
		}
		res, err := memory.Recall(*repo, strings.Join(fs.Args(), " "), memory.RecallOptions{IndexPath: *indexPath, Budget: *budget, Limit: *limit, MinCoverage: *minCov})
		if err != nil {
			fmt.Fprintf(stderr, "memory recall: %v\n", err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(res)
			return 0
		}
		if res.NotFound {
			fmt.Fprintln(stdout, "(not in memory)")
			return 0
		}
		for _, h := range res.Hits {
			fmt.Fprintf(stdout, "%s:%d: %s\n", h.File, h.Line, h.Text)
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown memory command %q\n", sub)
		return 2
	}
}

func runSyncMCP(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sync-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	home := fs.String("home", "", "home directory (default: current user home)")
	name := fs.String("name", "lovemachine", "MCP server name")
	command := fs.String("command", "love", "love binary command")
	db := fs.String("db", "", "worklog db path passed to love serve")
	dry := fs.Bool("dry-run", false, "print actions without writing")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *home == "" {
		var err error
		*home, err = os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(stderr, "sync-mcp: home: %v\n", err)
			return 1
		}
	}
	serverArgs := []string{"serve"}
	if *db != "" {
		serverArgs = append(serverArgs, "--db", *db)
	}
	actions, err := mcpconfig.Sync(*home, mcpconfig.ServerSpec{Name: *name, Command: *command, Args: serverArgs}, *dry)
	if err != nil {
		fmt.Fprintf(stderr, "sync-mcp: %v\n", err)
		return 1
	}
	for _, action := range actions {
		fmt.Fprintln(stdout, action)
	}
	return 0
}

func splitExec(args []string) ([]string, []string) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

func runGitLock(args []string, stdout, stderr io.Writer) int {
	before, command := splitExec(args)
	fs := flag.NewFlagSet("git lock", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", defaultStateDir(), "LoveMachine state directory")
	mode := fs.String("mode", "exclusive", "exclusive or shared")
	timeout := fs.Duration("timeout", 30*time.Second, "lock wait timeout")
	valued := map[string]bool{"state-dir": true, "mode": true, "timeout": true}
	if err := fs.Parse(normalizeFlagOrder(before, valued)); err != nil {
		return 2
	}
	if fs.NArg() != 1 || len(command) == 0 {
		fmt.Fprintln(stderr, "usage: love git lock <name> [--timeout 30s] -- <command> [args...]")
		return 2
	}
	lock, err := gitsafety.AcquireLock(gitsafety.LockOptions{
		StateDir: *stateDir, Name: fs.Arg(0), Mode: *mode, Timeout: *timeout,
		Owner: gitsafety.Owner{Task: "cli", AIKind: "cli", Host: hostname()},
	})
	if err != nil {
		fmt.Fprintf(stderr, "git lock: %v\n", err)
		if errors.Is(err, gitsafety.ErrLockTimeout) {
			return 75
		}
		return 1
	}
	defer lock.Release()
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(stderr, "git lock command: %v\n", err)
		return 1
	}
	return 0
}

func runGit(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "git command required: lock claim release heartbeat claims")
		return 2
	}
	if args[0] == "lock" {
		return runGitLock(args[1:], stdout, stderr)
	}
	sub := args[0]
	fs := flag.NewFlagSet("git "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", defaultStateDir(), "LoveMachine state directory")
	task := fs.String("task", "", "claim task id")
	ai := fs.String("ai", "cli", "AI kind")
	unit := fs.String("unit", "", "optional worker unit")
	mode := fs.String("mode", "write", "read or write")
	claimPath := fs.String("path", "", "path scope to claim")
	ownerPID := fs.Int("owner-pid", os.Getppid(), "owner process id")
	reason := fs.String("reason", "released", "release reason")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	claims := gitsafety.NewClaimStore(*stateDir)
	switch sub {
	case "claim":
		if *task == "" || *claimPath == "" {
			fmt.Fprintln(stderr, "usage: love git claim --task <task> --path <path> [--mode write]")
			return 2
		}
		claim, err := claims.Claim(gitsafety.ClaimInput{Task: *task, AIKind: *ai, Unit: *unit, Mode: *mode, Path: *claimPath, OwnerPID: *ownerPID, StaleAfter: 2 * time.Minute})
		if err != nil {
			fmt.Fprintf(stderr, "git claim: %v\n", err)
			if errors.Is(err, gitsafety.ErrOverlappingClaim) {
				return 65
			}
			return 1
		}
		fmt.Fprintf(stdout, "claim_id=%s status=%s\n", claim.ID, claim.Status)
		return 0
	case "release", "heartbeat":
		id := fs.Arg(0)
		if id == "" {
			fmt.Fprintf(stderr, "usage: love git %s <task-or-claim-id>\n", sub)
			return 2
		}
		var err error
		if sub == "release" {
			var changed int
			changed, err = claims.Release(id, *reason)
			if err == nil {
				fmt.Fprintf(stdout, "released=%d\n", changed)
			}
		} else {
			err = claims.Heartbeat(id)
			if err == nil {
				fmt.Fprintln(stdout, "heartbeat=ok")
			}
		}
		if err != nil {
			fmt.Fprintf(stderr, "git %s: %v\n", sub, err)
			return 1
		}
		return 0
	case "claims":
		list, err := claims.List()
		if err != nil {
			fmt.Fprintf(stderr, "git claims: %v\n", err)
			return 1
		}
		raw, err := json.MarshalIndent(list, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "git claims: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(raw))
		return 0
	default:
		fmt.Fprintf(stderr, "unknown git command %q\n", sub)
		return 2
	}
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "serve":
		return servecmd.Run(args[1:], stderr)
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "memory":
		return runMemory(args[1:], stdout, stderr)
	case "sync-mcp":
		return runSyncMCP(args[1:], stdout, stderr)
	case "git":
		return runGit(args[1:], stdout, stderr)
	case "projector":
		return projector.Run(args[1:], stderr)
	case "memory-facade":
		return memfacade.Run(args[1:], stderr)
	case "gateway":
		return gateway.Run(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, "love 0.1.0-dev")
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
