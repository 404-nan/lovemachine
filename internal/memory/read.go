package memory

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SearchHit is one matching line in a memory file.
// File, Line and Text are the original fields; the rest are set only by the
// ranked Search and omitted when empty.
type SearchHit struct {
	File    string  `json:"file"`
	Line    int     `json:"line"`
	Text    string  `json:"text"`
	Score   float64 `json:"score,omitempty"`
	Match   string  `json:"match,omitempty"`   // "exact" or "fuzzy"
	Heading string  `json:"heading,omitempty"` // nearest heading above the line
	Snippet string  `json:"snippet,omitempty"` // window around the match, for long lines
}

func skipDir(name string) bool {
	return name == ".git" || name == "node_modules" || strings.HasPrefix(name, ".lovemachine")
}

// ListFiles returns every markdown file in the memory repository, sorted.
func ListFiles(repo string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != repo && skipDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			return nil
		}
		rel, err := filepath.Rel(repo, path)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	return out, err
}

// Read returns one markdown file from the repository, cut at maxBytes (0 = whole file).
func Read(repo, rel string, maxBytes int) (string, error) {
	target, err := resolveInside(repo, rel)
	if err != nil {
		return "", err
	}
	if err := requireRegularFile(target, rel); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	return truncateUTF8(string(raw), maxBytes), nil
}
