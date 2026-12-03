package memory

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ikawaha/kagome/v2/tokenizer"
)

var (
	linkNameRe  = regexp.MustCompile(`\[\[([^\]]+)\]\]`)
	issueNameRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])#([0-9]+)`)
	asciiNameRe = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_.\-/]*[A-Za-z0-9]`)
	hexIDRe     = regexp.MustCompile(`^[0-9a-f]+$`)
	retiredMark = regexp.MustCompile(`\[(superseded|retracted) [0-9]{4}-[0-9]{2}-[0-9]{2}\]`)
)

var englishFunctionWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "been": true, "being": true, "but": true, "by": true,
	"can": true, "could": true, "did": true, "do": true, "does": true,
	"for": true, "from": true, "had": true, "has": true, "have": true,
	"how": true, "if": true, "in": true, "into": true, "is": true, "it": true,
	"its": true, "may": true, "might": true, "must": true, "no": true,
	"not": true, "of": true, "on": true, "or": true, "shall": true,
	"should": true, "so": true, "than": true, "that": true, "the": true,
	"their": true, "them": true, "then": true, "there": true, "these": true,
	"they": true, "this": true, "those": true, "to": true, "was": true,
	"were": true, "what": true, "when": true, "where": true, "which": true,
	"who": true, "whom": true, "whose": true, "why": true, "will": true,
	"with": true, "would": true, "yes": true,
}

func normalizeEntityName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Trim(s, ".-/_")
	return s
}

func addEntityName(out *[]string, seen map[string]bool, raw string) {
	name := normalizeEntityName(raw)
	if name == "" || seen[name] {
		return
	}
	seen[name] = true
	*out = append(*out, name)
}

func entityNames(text string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, m := range linkNameRe.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if cut := strings.IndexAny(name, "|#"); cut >= 0 {
			name = name[:cut]
		}
		addEntityName(&out, seen, name)
	}
	for _, m := range issueNameRe.FindAllStringSubmatch(text, -1) {
		addEntityName(&out, seen, "#"+m[1])
	}
	for _, m := range asciiNameRe.FindAllString(text, -1) {
		name := normalizeEntityName(m)
		if utf8.RuneCountInString(name) < 3 || englishFunctionWords[name] {
			continue
		}
		if len(name) >= 7 && hexIDRe.MatchString(name) {
			continue
		}
		addEntityName(&out, seen, name)
	}
	words, err := properNouns(text)
	if err != nil {
		return nil, err
	}
	for _, w := range words {
		addEntityName(&out, seen, w)
	}
	return out, nil
}

func properNouns(text string) ([]string, error) {
	t, err := jaTokenizer()
	if err != nil {
		return nil, err
	}
	if len(text) > 4000 {
		text = truncateUTF8(text, 4000)
	}
	var out []string
	for _, token := range t.Analyze(text, tokenizer.Search) {
		pos := token.POS()
		if len(pos) < 2 || pos[0] != "名詞" {
			continue
		}
		proper := pos[1] == "固有名詞"
		if !proper && !katakanaNoun(token.Surface, pos) {
			continue
		}
		w, ok := token.BaseForm()
		if !ok || w == "" || w == "*" {
			w = token.Surface
		}
		out = append(out, w)
	}
	return out, nil
}

func katakanaNoun(surface string, pos []string) bool {
	if len(pos) == 0 || pos[0] != "名詞" || utf8.RuneCountInString(surface) < 3 {
		return false
	}
	for _, r := range surface {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
			return false
		}
		if !unicode.Is(unicode.Katakana, r) && r != 'ー' {
			return false
		}
	}
	return true
}

func isRetiredLine(line string) bool {
	trim := strings.TrimSpace(line)
	return retiredMark.MatchString(line) || strings.HasPrefix(trim, "- ~~")
}

func factText(line string) string {
	fact := strings.TrimSpace(line)
	if e, ok := parseEntry(fact); ok {
		fact = e.fact
	} else {
		fact = strings.TrimSpace(strings.TrimPrefix(fact, "-"))
	}
	fact = retiredMark.ReplaceAllString(fact, "")
	fact = strings.TrimSpace(strings.TrimPrefix(fact, "~~"))
	return fact
}

func contentWordSetExcludingNames(line string, names []string) (map[string]bool, error) {
	words, err := contentWords(factText(line))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, w := range words {
		if isEntityWord(w, names) {
			continue
		}
		out[w] = true
	}
	if len(out) == 0 && len(words) != 0 {
		for _, w := range words {
			out[w] = true
		}
	}
	return out, nil
}

func isEntityWord(word string, names []string) bool {
	for _, name := range names {
		if word == name {
			return true
		}
		if strings.HasPrefix(name, "#") && word == strings.TrimPrefix(name, "#") {
			return true
		}
		if utf8.RuneCountInString(word) >= 3 && (strings.Contains(name, word) || strings.Contains(word, name)) {
			return true
		}
	}
	return false
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for w := range a {
		if b[w] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}
