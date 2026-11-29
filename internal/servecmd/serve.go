// Package servecmd wires the local stdio MCP server.
package servecmd

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/404-nan/lovemachine/internal/gitsafety"
	"github.com/404-nan/lovemachine/internal/memory"
	"github.com/404-nan/lovemachine/internal/store"
	"github.com/404-nan/lovemachine/internal/worklog"
)

type localAuthenticator struct {
	principal worklog.Principal
}

func (a localAuthenticator) Resolve(ctx context.Context, req *mcp.CallToolRequest) (worklog.Principal, error) {
	_ = ctx
	_ = req
	out := a.principal
	out.Scopes = append([]string(nil), out.Scopes...)
	return out, nil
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

type memoryAppendIn struct {
	Repo       string `json:"repo,omitempty"`
	File       string `json:"file"`
	Text       string `json:"text"`
	Source     string `json:"source"`
	Confidence string `json:"confidence,omitempty"`
}

type memoryAppendOut struct {
	Entry string `json:"entry"`
}

type memoryContextIn struct {
	Repo     string `json:"repo,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

type memoryContextOut struct {
	Context string `json:"context"`
}

type gitClaimIn struct {
	Task   string `json:"task"`
	AIKind string `json:"ai_kind,omitempty"`
	Unit   string `json:"unit,omitempty"`
	Mode   string `json:"mode"`
	Path   string `json:"path"`
}

type gitClaimOut struct {
	ClaimID string `json:"claim_id"`
	Status  string `json:"status"`
}

type gitReleaseIn struct {
	TaskOrClaimID string `json:"task_or_claim_id"`
	Reason        string `json:"reason,omitempty"`
}

type gitReleaseOut struct {
	Changed int `json:"changed"`
}

func addLocalTools(server *mcp.Server, memoryRepo, stateDir string) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "memory_append",
		Description: "Append one standardized, secret-scanned shared memory line.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: false, ReadOnlyHint: false},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in memoryAppendIn) (*mcp.CallToolResult, memoryAppendOut, error) {
		_ = ctx
		_ = req
		repo := in.Repo
		if repo == "" {
			repo = memoryRepo
		}
		confidence := in.Confidence
		if confidence == "" {
			confidence = "medium"
		}
		entry, err := memory.Append(repo, in.File, in.Text, in.Source, confidence, time.Now().UTC())
		if err != nil {
			return nil, memoryAppendOut{}, err
		}
		return nil, memoryAppendOut{Entry: entry}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memory_context",
		Description: "Read the short core/now shared-memory context.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in memoryContextIn) (*mcp.CallToolResult, memoryContextOut, error) {
		_ = ctx
		_ = req
		repo := in.Repo
		if repo == "" {
			repo = memoryRepo
		}
		maxBytes := in.MaxBytes
		if maxBytes <= 0 {
			maxBytes = 12000
		}
		ctxText, err := memory.Context(repo, maxBytes)
		if err != nil {
			return nil, memoryContextOut{}, err
		}
		return nil, memoryContextOut{Context: ctxText}, nil
	})

	claims := gitsafety.NewClaimStore(stateDir)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_claim",
		Description: "Claim a read/write path scope so overlapping agents do not edit the same files.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: false, ReadOnlyHint: false},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in gitClaimIn) (*mcp.CallToolResult, gitClaimOut, error) {
		_ = ctx
		_ = req
		ai := in.AIKind
		if ai == "" {
			ai = "agent"
		}
		claim, err := claims.Claim(gitsafety.ClaimInput{
			Task: in.Task, AIKind: ai, Unit: in.Unit, Mode: in.Mode, Path: in.Path,
			OwnerPID: os.Getpid(), StaleAfter: 2 * time.Minute,
		})
		if err != nil {
			return nil, gitClaimOut{}, err
		}
		return nil, gitClaimOut{ClaimID: claim.ID, Status: claim.Status}, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_release",
		Description: "Release a git path claim by task or claim id.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: false, ReadOnlyHint: false},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in gitReleaseIn) (*mcp.CallToolResult, gitReleaseOut, error) {
		_ = ctx
		_ = req
		reason := in.Reason
		if reason == "" {
			reason = "released"
		}
		changed, err := claims.Release(in.TaskOrClaimID, reason)
		if err != nil {
			return nil, gitReleaseOut{}, err
		}
		return nil, gitReleaseOut{Changed: changed}, nil
	})
}

// Run starts the local stdio MCP server. Stdio is a local trust boundary; use the
// HTTP memory-facade command when a bearer-authenticated network surface is needed.
func Run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", defaultStateDir(), "local LoveMachine state directory")
	dbPath := fs.String("db", "", "worklog SQLite path (default STATE_DIR/lovemachine.db)")
	identity := fs.String("identity", "local-user", "local principal identity")
	memoryRepo := fs.String("memory-repo", defaultMemoryRepo(), "shared memory repository")
	admin := fs.Bool("admin", false, "grant admin scope to the local stdio principal")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *dbPath == "" {
		*dbPath = filepath.Join(*stateDir, "lovemachine.db")
	}
	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o700); err != nil {
		fmt.Fprintf(stderr, "serve: create db dir: %v\n", err)
		return 1
	}
	db, err := store.Open(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "serve: open db: %v\n", err)
		return 1
	}
	defer db.Close()
	w, err := worklog.New(db, nil)
	if err != nil {
		fmt.Fprintf(stderr, "serve: open worklog: %v\n", err)
		return 1
	}
	scopes := []string{"read", "worklog_write", "commander"}
	if *admin {
		scopes = append(scopes, "admin")
	}
	server := worklog.NewMCPServer(w, localAuthenticator{principal: worklog.Principal{Identity: *identity, Scopes: scopes}})
	addLocalTools(server, *memoryRepo, *stateDir)
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintf(stderr, "serve: %v\n", err)
		return 1
	}
	return 0
}
