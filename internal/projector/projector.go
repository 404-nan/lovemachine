// Package projector は external-memory/ の curated markdown から projection.json を作る。
// scan に引っかかったら fail-closed で生成しない。
package projector

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/404-nan/lovemachine/internal/scan"
)

const (
	// MaxSectionBytes は 1 section の上限。超過は失敗。
	MaxSectionBytes = 8 * 1024
	// MaxTotalBytes は全 section 合計の上限。超過は失敗。
	MaxTotalBytes = 20 * 1024

	SchemaVersion = 1
)

type Section struct {
	Name  string `json:"name"`
	Hash  string `json:"hash"` // sha256(body) hex
	Bytes int    `json:"bytes"`
	Body  string `json:"body"`
}

type Projection struct {
	SchemaVersion int       `json:"schemaVersion"`
	GeneratedAt   string    `json:"generatedAt"` // RFC3339 UTC
	ContentHash   string    `json:"contentHash"` // sha256 over canonical section 連結
	Sections      []Section `json:"sections"`
}

// ScanError はソースファイルが scan に引っかかったときのエラー。fail-closed 用。
type ScanError struct {
	File   string
	Status scan.Status
}

func (e *ScanError) Error() string {
	return fmt.Sprintf("scan failed closed: %s status=%s", e.File, e.Status)
}

// Build は srcDir の *.md を読み、scan して Projection を返す。
// 1件でも clean 以外ならエラーで何も返さない（fail-closed）。
func Build(srcDir string, now time.Time) (*Projection, error) {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return nil, fmt.Errorf("read src dir: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if filepath.Ext(e.Name()) == ".md" {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, errors.New("no .md files in source dir")
	}

	sections := make([]Section, 0, len(names))
	total := 0
	for _, n := range names {
		path := filepath.Join(srcDir, n)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", n, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("source %s is not a regular file", n)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", n, err)
		}
		body := string(raw)
		res := scan.Scan(body)
		if res.Status != scan.StatusClean {
			// 本文をエラーメッセージに含めない。ファイル名とstatusだけ。
			return nil, &ScanError{File: n, Status: res.Status}
		}
		if len(raw) > MaxSectionBytes {
			return nil, fmt.Errorf("section %s exceeds %d bytes", n, MaxSectionBytes)
		}
		total += len(raw)
		if total > MaxTotalBytes {
			return nil, fmt.Errorf("total size exceeds %d bytes", MaxTotalBytes)
		}
		sum := sha256.Sum256(raw)
		sections = append(sections, Section{
			Name:  n,
			Hash:  hex.EncodeToString(sum[:]),
			Bytes: len(raw),
			Body:  body,
		})
	}

	// contentHash は section 名と本文の canonical 連結に対する sha256。
	// JSON 表現に依存しないよう null 区切りで連結する。
	h := sha256.New()
	for _, s := range sections {
		h.Write([]byte(s.Name))
		h.Write([]byte{0})
		h.Write([]byte(s.Body))
		h.Write([]byte{0})
	}

	return &Projection{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now.UTC().Format(time.RFC3339),
		ContentHash:   hex.EncodeToString(h.Sum(nil)),
		Sections:      sections,
	}, nil
}

// Marshal は Projection を安定した JSON にする。
func Marshal(p *Projection) ([]byte, error) {
	return json.MarshalIndent(p, "", "  ")
}

// WriteAtomic は tmp ファイルに書いて rename する。失敗時に partial ファイルを残さない。
func WriteAtomic(p *Projection, outPath string) error {
	data, err := Marshal(p)
	if err != nil {
		return err
	}
	dir := filepath.Dir(outPath)
	tmp, err := os.CreateTemp(dir, ".projection-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp: %w", err)
	}
	tmpName := tmp.Name()
	// 失敗経路では必ず tmp を消す。rename 成功後は存在しないので無害。
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp: %w", err)
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// Run は `love projector` の CLI エントリ。終了コードを返す。
func Run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("projector", flag.ContinueOnError)
	fs.SetOutput(stderr)
	src := fs.String("src", "external-memory", "source directory of curated markdown")
	out := fs.String("out", "projection.json", "output path of projection.json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	p, err := Build(*src, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "projector: %v\n", err)
		return 1
	}
	if err := WriteAtomic(p, *out); err != nil {
		fmt.Fprintf(stderr, "projector: %v\n", err)
		return 1
	}
	return 0
}
