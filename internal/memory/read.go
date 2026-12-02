package memory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SearchHit is one matching line in a memory file.
type SearchHit struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Text string `json:"text"`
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

// Search finds lines containing every space-separated term (case-insensitive).
func Search(repo, query string, limit int) ([]SearchHit, error) {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return nil, errors.New("search query is empty")
	}
	if limit <= 0 {
		limit = 30
	}
	files, err := ListFiles(repo)
	if err != nil {
		return nil, err
	}
	var hits []SearchHit
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(raw), "\n") {
			lower := strings.ToLower(line)
			ok := true
			for _, t := range terms {
				if !strings.Contains(lower, t) {
					ok = false
					break
				}
			}
			if ok {
				hits = append(hits, SearchHit{File: rel, Line: i + 1, Text: truncateUTF8(line, 600)})
				if len(hits) >= limit {
					return hits, nil
				}
			}
		}
	}
	return hits, nil
}
