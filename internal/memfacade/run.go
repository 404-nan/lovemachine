package memfacade

import (
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/404-nan/lovemachine/internal/config"
)

// Run は `love memory-facade` の CLI エントリ。localhost にのみ listen する。
func Run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("memory-facade", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "config.json", "path to config JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "memory-facade: %v\n", err)
		return 1
	}
	if cfg.MemoryFacade.Token == "" {
		fmt.Fprintln(stderr, "memory-facade: memory_facade.token is required (use env:NAME reference)")
		return 1
	}
	listen := cfg.MemoryFacade.Listen
	if listen == "" {
		listen = "127.0.0.1:8421"
	}
	// localhost 以外の listen を拒否する。公開口は gateway の責務。
	host, _, err := net.SplitHostPort(listen)
	if err != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
		fmt.Fprintf(stderr, "memory-facade: listen must be loopback, got %q\n", listen)
		return 1
	}
	loader := &Loader{Path: cfg.MemoryFacade.ProjectionPath}
	// 起動時にも scan を通す。毒入りでは起動しない。
	if _, err := loader.Load(); err != nil {
		fmt.Fprintf(stderr, "memory-facade: %v\n", err)
		return 1
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintf(stderr, "memory-facade: listen: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "memory-facade: listening on %s\n", listen)
	if err := http.Serve(ln, Handler(loader, cfg.MemoryFacade.Token)); err != nil {
		fmt.Fprintf(stderr, "memory-facade: serve: %v\n", err)
		return 1
	}
	return 0
}
