package gateway

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/404-nan/lovemachine/internal/config"
)

const runUsage = `usage: love gateway <serve|worker|card> [flags]

  serve  --config love.json   remote MCP (/mcp) and JSON API (/api) for any AI
  worker --url URL --think-command PATH
                              answer queued deep-thinking jobs while this machine is up
  card   --memory-repo DIR    print the paste-in text for apps without MCP
`

// Run は `love gateway` の CLI 入口。
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, runUsage)
		return 2
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stderr)
	case "worker":
		return runWorker(args[1:], stderr)
	case "card":
		return runCard(args[1:], stdout, stderr)
	default:
		fmt.Fprint(stderr, runUsage)
		return 2
	}
}

func runCard(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gateway card", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("memory-repo", os.Getenv("LOVEMACHINE_MEMORY_REPO"), "shared memory repository")
	maxBytes := fs.Int("max-bytes", 6000, "maximum bytes of the card")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *repo == "" {
		fmt.Fprintln(stderr, "gateway card: --memory-repo is required")
		return 2
	}
	t, err := EnterText(*repo, *maxBytes)
	if err != nil {
		fmt.Fprintf(stderr, "gateway card: %v\n", err)
		return 1
	}
	fmt.Fprint(stdout, t)
	return 0
}

// resolveHermesToken は gateway.hermes_token の env:NAME 参照を値に解決する。
// 参照だけを許し（平文・"env:"のみ・前後の空白付きは拒否）、未設定・空の環境変数も拒否する。
// 省略（空）は「鍵なし」で、そのまま空を返す。エラーには変数名だけを出し、値は出さない。
func resolveHermesToken(ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	name, ok := strings.CutPrefix(ref, "env:")
	if !ok || name == "" || name != strings.TrimSpace(name) {
		return "", errors.New("gateway.hermes_token must be an env:NAME reference")
	}
	val, ok := os.LookupEnv(name)
	if !ok {
		return "", fmt.Errorf("gateway.hermes_token references unset environment variable %q", name)
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("gateway.hermes_token references an empty environment variable %q", name)
	}
	return val, nil
}

func runServe(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("gateway serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "love.json", "path to config JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 1
	}
	g := cfg.Gateway
	// hermes_token は Gateway だけの資格なので、Load ではなくここで解決する。
	hermesToken, err := resolveHermesToken(g.HermesToken)
	if err != nil {
		fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 1
	}
	listen := g.Listen
	if listen == "" {
		listen = "127.0.0.1:8420"
	}
	if err := CheckLoopback(listen); err != nil {
		fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 1
	}
	stateDir := cfg.StateDir
	if stateDir == "" {
		home, _ := os.UserHomeDir()
		stateDir = filepath.Join(home, ".local", "state", "lovemachine")
	}
	srv, err := New(Options{
		PublicURL:       g.PublicURL,
		AllowedHosts:    g.AllowedHosts,
		MemoryRepo:      g.MemoryRepo,
		StateDir:        stateDir,
		Token:           g.Token,
		HermesToken:     hermesToken,
		OwnerPassphrase: g.OwnerPassphrase,
		ThinkCommand:    g.ThinkCommand,
	})
	if err != nil {
		fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 1
	}
	defer srv.Close()
	hs := &http.Server{Addr: listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(stderr, "gateway: listening on %s (oauth=%v token=%v hermes=%v)\n", listen, g.OwnerPassphrase != "", g.Token != "", hermesToken != "")
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "gateway: %v\n", err)
		return 1
	}
	return 0
}
