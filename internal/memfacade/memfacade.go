// Package memfacade は projection.json だけを読む read-only MCP サーバ。
// localhost のみ listen、bearer token 必須、tool は 2 つだけ。
// serve 時にも projection を scan する fail-closed 二重防御。
// subprocess / git / canonical repo / network egress は一切使わない。
package memfacade

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/404-nan/lovemachine/internal/projector"
	"github.com/404-nan/lovemachine/internal/scan"
)

// ErrPoisoned は projection の内容が scan に引っかかったときのエラー。
// 本文は含めない。
var ErrPoisoned = errors.New("projection content failed scan; refusing to serve")

// Loader は projection を読み、serve 前に scan する。fail-closed。
type Loader struct {
	Path string
}

// Load は projection.json を読む。ファイル全体ではなく各 section body だけを scan する。
// （hash の hex 64文字が secret 検出器に誤検出されうるため）
// 1件でも clean 以外なら ErrPoisoned。
func (l *Loader) Load() (*projector.Projection, error) {
	raw, err := os.ReadFile(l.Path)
	if err != nil {
		return nil, fmt.Errorf("read projection: %w", err)
	}
	var p projector.Projection
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse projection: %w", err)
	}
	for _, s := range p.Sections {
		res := scan.Scan(s.Body)
		if res.Status != scan.StatusClean {
			return nil, ErrPoisoned
		}
	}
	return &p, nil
}

// NewMCPServer は tool 2 つだけを持つ MCP server を作る。
// resources/prompts capability は一切追加しない。
func NewMCPServer(loader *Loader) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "love-memory-facade",
		Version: "0.1.0",
	}, nil)

	type externalContextIn struct {
		Section string `json:"section,omitempty" jsonschema:"section name to return; omit for all sections"`
	}
	type externalContextOut struct {
		Content string `json:"content"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_external_context",
		Description: "Return curated external memory context (all sections, or one section by name).",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in externalContextIn) (*mcp.CallToolResult, externalContextOut, error) {
		p, err := loader.Load()
		if err != nil {
			// fail-closed: 毒入りprojectionはエラーで返さない
			return nil, externalContextOut{}, err
		}
		if in.Section == "" {
			var b strings.Builder
			for _, sec := range p.Sections {
				fmt.Fprintf(&b, "## %s\n\n%s\n", sec.Name, sec.Body)
			}
			return nil, externalContextOut{Content: b.String()}, nil
		}
		for _, sec := range p.Sections {
			if sec.Name == in.Section {
				return nil, externalContextOut{Content: sec.Body}, nil
			}
		}
		return nil, externalContextOut{}, fmt.Errorf("unknown section %q", in.Section)
	})

	type metaIn struct{}
	type metaOut struct {
		SchemaVersion int      `json:"schemaVersion"`
		GeneratedAt   string   `json:"generatedAt"`
		ContentHash   string   `json:"contentHash"`
		Sections      []string `json:"sections"`
		Hashes        []string `json:"hashes"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_projection_meta",
		Description: "Return projection metadata: schemaVersion, generatedAt, contentHash, section names and hashes.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in metaIn) (*mcp.CallToolResult, metaOut, error) {
		p, err := loader.Load()
		if err != nil {
			return nil, metaOut{}, err
		}
		out := metaOut{
			SchemaVersion: p.SchemaVersion,
			GeneratedAt:   p.GeneratedAt,
			ContentHash:   p.ContentHash,
		}
		for _, sec := range p.Sections {
			out.Sections = append(out.Sections, sec.Name)
			out.Hashes = append(out.Hashes, sec.Hash)
		}
		return nil, out, nil
	})

	return s
}

// Handler は bearer token 認証 middleware で包んだ streamable HTTP handler。
// token が一致しない全ての request は 401。比較は constant-time。
func Handler(loader *Loader, token string) http.Handler {
	srv := NewMCPServer(loader)
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	tok := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		h := r.Header.Get("Authorization")
		if !strings.HasPrefix(h, prefix) ||
			subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(h, prefix)), tok) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	})
}
