// Package scan は memory projector / worklog capture / memory facade で共通利用する
// secret・PII・injection の保存前検査器。
//
// オフセットはすべて入力文字列へのバイトオフセット（Goのregexpが返すものと同じ）。
// マルチバイト文字をまたいでもバイト単位で処理する限り文字が壊れない。
// findings には秘密の本文を絶対に含めない。span の参照は元 body を持つ呼び出し側だけが行う。
package scan

import (
	"encoding/base64"
	"encoding/hex"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

const ScannerVersion = "scan-v2"

type Status string

const (
	StatusClean       Status = "clean"
	StatusRedacted    Status = "redacted"
	StatusQuarantined Status = "quarantined"
	StatusRejected    Status = "rejected"
)

type Severity string

const (
	SeverityLow    Severity = "low"
	SeverityMedium Severity = "medium"
	SeverityHigh   Severity = "high"
)

type Finding struct {
	Type     string   `json:"type"` // "secret" | "pii" | "injection"
	Name     string   `json:"name"` // 検出器名
	Severity Severity `json:"severity"`
	Start    int      `json:"start"` // バイトオフセット
	End      int      `json:"end"`
}

type Result struct {
	Status           Status    `json:"status"`
	Findings         []Finding `json:"findings,omitempty"`
	RedactedBody     string    `json:"redacted_body"`
	InjectionWarning bool      `json:"injection_warning,omitempty"`
}

// Scan は body を検査し判定結果を返す。
// rejected のとき RedactedBody は空（呼び出し側は一切保存しないこと）。
// redacted のとき RedactedBody に秘密spanを [REDACTED:type] 置換した本文が入る。
func Scan(body string) Result {
	// 原文だけでなく、ゼロ幅・全角・改行分割・base64をほぐした面も検査する。
	// 変種側のfindingsは保存/redaction位置として信用しないため、検出だけに使う。
	bodySecrets := detectSecrets(body)
	secrets := append([]Finding(nil), bodySecrets...)
	pii := detectPII(body)
	inj := detectInjection(body)
	bodySecretKeys := canonicalSecretCounts(body, bodySecrets)
	unmappableMediumSecret := false
	for _, variant := range scanVariants(body) {
		variantSecrets := filterIndependentULIDVariantSecrets(body, variant, detectSecrets(variant))
		variantSecretKeys := canonicalSecretCounts(variant, variantSecrets)
		for key, count := range variantSecretKeys {
			if count > bodySecretKeys[key] {
				unmappableMediumSecret = true
				break
			}
		}
		secrets = append(secrets, variantSecrets...)
		inj = append(inj, detectInjection(variant)...)
	}
	// 句読点・空白・format control を除去した面では、known prefix を持つ
	// high-confidence secret だけを見る。汎用高エントロピー判定へは使わない
	// （普通の英単語連結を秘密扱いしすぎないため）。
	compactKnown := compactKnownSecretSurface(normalizedScanFlat(body))
	for _, f := range detectSecrets(compactKnown) {
		if f.Severity == SeverityHigh {
			secrets = append(secrets, f)
		}
	}

	whitespaceless := removeScanWhitespace(normalizedScanFlat(body))
	whitespacelessHighSecret := false
	for _, f := range detectSecrets(whitespaceless) {
		if f.Severity == SeverityHigh {
			whitespacelessHighSecret = true
			break
		}
	}
	whitespaceSplitOccurrences := compactWhitespaceSplitOccurrences(detectWhitespaceSplitOccurrences(body))
	for _, occ := range whitespaceSplitOccurrences {
		if occ.coveredByFindings(bodySecrets) {
			continue
		}
		unmappableMediumSecret = true
		secrets = append(secrets, Finding{"secret", "whitespace_split_high_entropy_token", SeverityMedium, occ.start, occ.end})
	}

	findings := make([]Finding, 0, len(secrets)+len(pii)+len(inj))
	findings = append(findings, secrets...)
	findings = append(findings, pii...)
	findings = append(findings, inj...)
	sort.Slice(findings, func(i, j int) bool { return findings[i].Start < findings[j].Start })

	res := Result{Status: StatusClean, Findings: findings, RedactedBody: body}
	res.InjectionWarning = len(inj) > 0

	hasHighSecret, hasMediumSecret, hasHighInj := false, false, false
	for _, f := range secrets {
		if f.Severity == SeverityHigh {
			hasHighSecret = true
		}
		if f.Severity == SeverityMedium {
			hasMediumSecret = true
		}
	}
	if whitespacelessHighSecret {
		hasHighSecret = true
	}
	if len(whitespaceSplitOccurrences) > 0 {
		hasMediumSecret = true
	}
	for _, f := range inj {
		if f.Severity == SeverityHigh {
			hasHighInj = true
		}
	}

	redactedBody := body
	if hasMediumSecret {
		// variant面のoffsetは原文へ写せないので、redactionには原文で検出したspanだけを使う。
		// 原文に対応するspanがない変種だけのmedium secretは、位置を推測せず全体を伏せる。
		if unmappableMediumSecret {
			redactedBody = "[REDACTED:unmappable_secret]"
		} else {
			redactedBody = redact(body, bodySecrets)
		}
	}

	switch {
	case hasHighSecret:
		// §8.1: high confidence secret は event も作らず reject。本文を一切返さない。
		res.Status = StatusRejected
		res.RedactedBody = ""
	case hasHighInj:
		// injection high は保存自体は許すが quarantined 扱い（§8.1）
		res.Status = StatusQuarantined
		res.RedactedBody = redactedBody
	case hasMediumSecret:
		res.Status = StatusRedacted
		res.RedactedBody = redactedBody
	}
	return res
}

func canonicalSecretCounts(body string, secrets []Finding) map[string]int {
	counts := map[string]int{}
	for _, f := range secrets {
		if f.Severity != SeverityMedium && f.Severity != SeverityHigh {
			continue
		}
		if f.Start < 0 || f.End < f.Start || f.End > len(body) {
			continue
		}
		key := canonicalSecretText(body[f.Start:f.End])
		if key != "" {
			counts[key]++
		}
	}
	return counts
}

func canonicalSecretText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		if r >= '！' && r <= '～' {
			r = r - 0xFEE0
		}
		b.WriteRune(r)
	}
	return b.String()
}

// redact は secret findings の span を [REDACTED:<name>] に置き換える。
// 重複spanはマージしてから後ろ順に置換する（バイトオフセット前提）。
func redact(body string, secrets []Finding) string {
	type span struct{ s, e int }
	spans := make([]span, 0, len(secrets))
	names := make(map[span]string)
	for _, f := range secrets {
		if f.Severity == SeverityLow {
			continue
		}
		spans = append(spans, span{f.Start, f.End})
		names[span{f.Start, f.End}] = f.Name
	}
	if len(spans) == 0 {
		return body
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].s < spans[j].s })
	merged := make([]span, 0, len(spans))
	nameByMerged := make(map[span]string)
	for _, sp := range spans {
		if len(merged) > 0 && sp.s <= merged[len(merged)-1].e {
			prev := merged[len(merged)-1]
			if sp.e > prev.e {
				merged[len(merged)-1].e = sp.e
			}
			continue
		}
		merged = append(merged, sp)
		nameByMerged[sp] = names[sp]
	}
	out := body
	for i := len(merged) - 1; i >= 0; i-- {
		m := merged[i]
		out = out[:m.s] + "[REDACTED:" + nameByMerged[m] + "]" + out[m.e:]
	}
	return out
}

func normalizedScanFlat(body string) string {
	var b strings.Builder
	for _, r := range body {
		// zero-width / BOM / directional marksを落とす
		if unicode.Is(unicode.Cf, r) {
			continue
		}
		// full-width ASCII だけASCIIへ寄せる
		if r >= '！' && r <= '～' {
			r = r - 0xFEE0
		}
		b.WriteRune(r)
	}
	return b.String()
}

func removeScanWhitespace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// scanVariants は検査専用の正規化面を返す。redaction spanには使わない。
func scanVariants(body string) []string {
	seen := map[string]bool{body: true}
	var out []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	flat := normalizedScanFlat(body)
	add(flat)
	// 単語を改行で割る回避を、改行除去面と空白正規化面で拾う。
	add(strings.NewReplacer("\r", "", "\n", "").Replace(flat))
	add(strings.Join(strings.Fields(flat), " "))
	// base64らしい長いtokenをdecodeして中身も検査する。
	// 改行除去面も見ることで、base64本体を改行で割る回避を拾う。
	collapsed := strings.NewReplacer("\r", "", "\n", "").Replace(flat)
	fields := strings.Join(strings.Fields(flat), " ")
	for _, surface := range []string{flat, collapsed, fields} {
		for _, tok := range reBase64ish.FindAllString(surface, -1) {
			if len(tok) > 4096 {
				continue
			}
			if dec, ok := decodeBase64Token(tok); ok {
				add(string(dec))
			}
		}
		for _, tok := range reHexEncoded.FindAllString(surface, -1) {
			if len(tok) > 4096 || len(tok)%2 != 0 {
				continue
			}
			if dec, err := hex.DecodeString(tok); err == nil && printableDecoded(dec) {
				add(string(dec))
			}
		}
		if len(rePercentEscape.FindAllString(surface, -1)) >= 3 {
			if dec := decodePercentSequences(surface); dec != surface {
				add(dec)
			}
		}
	}
	return out
}

func decodePercentSequences(s string) string {
	locs := rePercentEscape.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		b.WriteString(s[last:loc[0]])
		if raw, err := hex.DecodeString(s[loc[0]+1 : loc[0]+3]); err == nil {
			b.WriteByte(raw[0])
		} else {
			b.WriteString(s[loc[0]:loc[1]])
		}
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func printableDecoded(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	for _, r := range string(raw) {
		if r != '\n' && r != '\r' && r != '\t' && unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func decodeBase64Token(tok string) ([]byte, bool) {
	if len(tok)%4 == 1 {
		return nil, false
	}
	padded := tok
	if rem := len(tok) % 4; rem != 0 {
		padded += strings.Repeat("=", 4-rem)
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		if dec, err := enc.DecodeString(padded); err == nil && printableDecoded(dec) {
			return dec, true
		}
	}
	return nil, false
}

func compactKnownSecretSurface(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && isWhitespaceTokenByte(byte(r)) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// --- 検出器 ---

var prefixDetectors = []struct {
	name string
	re   *regexp.Regexp
}{
	{"openai_key", regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)},
	{"github_pat", regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`)},
	{"github_token", regexp.MustCompile(`ghp_[A-Za-z0-9]{20,}`)},
	{"slack_token", regexp.MustCompile(`xox[bp]-[A-Za-z0-9-]{10,}`)},
	{"slack_app_token", regexp.MustCompile(`xapp-[A-Za-z0-9-]{20,}`)},
	{"github_oauth_token", regexp.MustCompile(`gho_[A-Za-z0-9]{20,}`)},
	{"github_user_server_refresh_token", regexp.MustCompile(`gh[usr]_[A-Za-z0-9]{20,}`)},
	{"google_api_key", regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`)},
	{"gitlab_pat", regexp.MustCompile(`glpat-[A-Za-z0-9_-]{20,}`)},
	{"npm_token", regexp.MustCompile(`npm_[A-Za-z0-9]{30,}`)},
	{"telegram_bot_token", regexp.MustCompile(`\b\d{5,12}:[A-Za-z0-9_-]{30,}`)},
	{"slack_webhook_url", regexp.MustCompile(`https://hooks\.slack\.com/services/[A-Za-z0-9]{8,16}/[A-Za-z0-9]{8,16}/[A-Za-z0-9]{20,}`)},
	{"stripe_live_key", regexp.MustCompile(`(?:sk|rk)_live_[A-Za-z0-9]{16,}`)},
	{"aws_access_key_id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"discord_bot_token", regexp.MustCompile(`\b[A-Za-z0-9_-]{23,28}\.[A-Za-z0-9_-]{6}\.[A-Za-z0-9_-]{25,40}\b`)},
	{"jwt", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}`)},
}

var (
	rePrivKeyBlock  = regexp.MustCompile(`(?s)-{5}BEGIN [A-Z0-9 ]*PRIVATE KEY-{5}.*?-{5}END [A-Z0-9 ]*PRIVATE KEY-{5}`)
	rePrivKeyHeader = regexp.MustCompile(`-{5}BEGIN [A-Z0-9 ]*PRIVATE KEY-{5}`)
	// 行頭限定にすると文章中の KEY=value 漏洩を拾えないので、非単語文字の後なら許可する。
	// 誤検出はエントロピーと文字クラス多様性のチェックで抑える。
	reEnvAssign     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])(?:export\s+)?(?:[A-Za-z0-9_]*(?:KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL)[A-Za-z0-9_]*)\s*["']?\s*[:=]\s*"?'?([A-Za-z0-9+/=_-]{16,})"?'?`)
	reToken         = regexp.MustCompile(`[A-Za-z0-9_-]{40,}`)
	reTokenWide     = regexp.MustCompile(`[A-Za-z0-9_+/-]{40,}={0,2}`)
	reTokenSplit    = regexp.MustCompile(`[A-Za-z0-9_+/-]{8,}(?:\r?\n[A-Za-z0-9_+/-]{1,})+={0,2}`)
	reBase64ish     = regexp.MustCompile(`[A-Za-z0-9+/_-]{20,}={0,2}`)
	reHexEncoded    = regexp.MustCompile(`[0-9a-fA-F]{32,}`)
	rePercentEscape = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	reHex64         = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reEmail         = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	rePhone         = regexp.MustCompile(`(?:\+81[- ]?)?0\d{1,4}[- ]\d{1,4}[- ]\d{4}`)
)

type charClass struct {
	lower, upper, digit bool
}

func classes(s string) charClass {
	var c charClass
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] >= 'a' && s[i] <= 'z':
			c.lower = true
		case s[i] >= 'A' && s[i] <= 'Z':
			c.upper = true
		case s[i] >= '0' && s[i] <= '9':
			c.digit = true
		}
	}
	return c
}

func (c charClass) count() int {
	n := 0
	if c.lower {
		n++
	}
	if c.upper {
		n++
	}
	if c.digit {
		n++
	}
	return n
}

// shannonEntropy はバイト列の1バイトあたりのエントロピー（bits）。
func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var freq [256]int
	for i := 0; i < len(s); i++ {
		freq[s[i]]++
	}
	n := float64(len(s))
	var h float64
	for _, f := range freq {
		if f == 0 {
			continue
		}
		p := float64(f) / n
		h -= p * math.Log2(p)
	}
	return h
}

func overlaps(start, end int, fs []Finding) bool {
	for _, f := range fs {
		if start < f.End && end > f.Start {
			return true
		}
	}
	return false
}

func highEntropyToken(tok string) bool {
	if len(tok) < 40 || reHex64.MatchString(tok) {
		return false
	}
	if dec, err := base64.StdEncoding.DecodeString(tok); err == nil && strings.Contains(string(dec), " ") {
		return false
	}
	return classes(tok).count() >= 2 && shannonEntropy(tok) >= 4.3
}

type whitespaceFragment struct {
	text       string
	start, end int
	useful     bool
}

type whitespaceSplitOccurrence struct {
	start, end int
	fragments  []whitespaceFragment
}

func isWhitespaceTokenByte(b byte) bool {
	if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
		return true
	}
	switch b {
	case '_', '+', '/', '-', '=':
		return true
	}
	return false
}

func completeLoveULID(s string) bool {
	if len(s) != 26 {
		return false
	}
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(alphabet, s[i]) < 0 {
			return false
		}
	}
	return true
}

func completeLoveULIDLines(token string) bool {
	parts := strings.Split(strings.ReplaceAll(token, "\r", ""), "\n")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if !completeLoveULID(part) {
			return false
		}
	}
	return true
}

func completeLoveULIDConcatenation(token string) bool {
	if len(token) < 52 || len(token)%26 != 0 {
		return false
	}
	for start := 0; start < len(token); start += 26 {
		if !completeLoveULID(token[start : start+26]) {
			return false
		}
	}
	return true
}

func completeULIDChunksAreSeparateFragments(body, token string) bool {
	if !completeLoveULIDConcatenation(token) {
		return false
	}
	chunkIndex := 0
	chunkCount := len(token) / 26
	for _, run := range whitespaceTokenRuns(body) {
		for _, fragment := range run {
			if chunkIndex >= chunkCount {
				return true
			}
			start := chunkIndex * 26
			if fragment.text == token[start:start+26] {
				chunkIndex++
			}
		}
	}
	return chunkIndex == chunkCount
}

func independentCompleteTokenLines(token string) bool {
	parts := strings.Split(strings.ReplaceAll(token, "\r", ""), "\n")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if !independentCompleteToken(part) {
			return false
		}
	}
	return true
}

func independentCompleteTokenConcatenation(body, token string) bool {
	if token == "" || len(token) > 4096 {
		return false
	}
	var fragments []string
	for _, run := range whitespaceTokenRuns(body) {
		for _, fragment := range run {
			if independentCompleteToken(fragment.text) {
				fragments = append(fragments, fragment.text)
			}
		}
	}
	if len(fragments) < 2 {
		return false
	}
	next := make([]int, len(token)+1)
	for i := range next {
		next[i] = -1
	}
	next[len(token)] = 0
	for i := len(fragments) - 1; i >= 0; i-- {
		cur := append([]int(nil), next...)
		fragment := fragments[i]
		for pos := 0; pos+len(fragment) <= len(token); pos++ {
			if token[pos:pos+len(fragment)] != fragment || next[pos+len(fragment)] < 0 {
				continue
			}
			if count := next[pos+len(fragment)] + 1; count > cur[pos] {
				cur[pos] = count
			}
		}
		next = cur
	}
	return next[0] >= 2
}

func filterIndependentULIDVariantSecrets(body, variant string, findings []Finding) []Finding {
	out := make([]Finding, 0, len(findings))
	for _, f := range findings {
		if f.Name == "high_entropy_token" && f.Start >= 0 && f.End >= f.Start && f.End <= len(variant) {
			token := variant[f.Start:f.End]
			if independentCompleteTokenConcatenation(body, token) {
				continue
			}
		}
		out = append(out, f)
	}
	return out
}

func usefulWhitespaceFragment(s string) bool {
	return len(s) >= 3 && classes(s).count() >= 2 && !completeLoveULID(s)
}

func whitespaceTokenRuns(body string) [][]whitespaceFragment {
	var runs [][]whitespaceFragment
	var run []whitespaceFragment
	pieceStart := -1
	flushPiece := func(end int) {
		if pieceStart < 0 {
			return
		}
		text := body[pieceStart:end]
		run = append(run, whitespaceFragment{
			text: text, start: pieceStart, end: end, useful: usefulWhitespaceFragment(text),
		})
		pieceStart = -1
	}
	flushRun := func() {
		if len(run) > 0 {
			runs = append(runs, run)
			run = nil
		}
	}
	for i, r := range body {
		if r < 128 && isWhitespaceTokenByte(byte(r)) {
			if pieceStart < 0 {
				pieceStart = i
			}
			continue
		}
		flushPiece(i)
		if unicode.IsSpace(r) {
			continue
		}
		flushRun()
	}
	flushPiece(len(body))
	flushRun()
	return runs
}

func joinWhitespaceFragments(fragments []whitespaceFragment) string {
	var b strings.Builder
	for _, fragment := range fragments {
		b.WriteString(fragment.text)
	}
	return b.String()
}

func allASCIILowerLetters(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func allASCIIUpperLetters(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	return true
}

func asciiLettersOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !(s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
			return false
		}
	}
	return true
}

func plausibleLowerWordToken(s string) bool {
	if !allASCIILowerLetters(s) || len(s) < 3 || len(s) > 14 {
		return false
	}
	if len(s) <= 6 {
		return true
	}
	vowels := 0
	ascending := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case 'a', 'e', 'i', 'o', 'u':
			vowels++
		}
		if i > 0 && s[i] == s[i-1]+1 {
			ascending++
		}
	}
	if ascending*2 >= len(s)-1 {
		return false
	}
	return vowels*10 >= len(s)*2 && vowels*4 <= len(s)*3
}

func plausibleCamelIdentifierToken(s string) bool {
	if !asciiLettersOnly(s) || len(s) < 4 || allASCIILowerLetters(s) || allASCIIUpperLetters(s) {
		return false
	}
	upper := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			upper++
		}
	}
	if upper == 0 || upper*10 > len(s)*4 {
		return false
	}
	for i := 0; i < len(s); {
		if s[i] < 'A' || s[i] > 'Z' {
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] >= 'A' && s[j] <= 'Z' {
			j++
		}
		if j < len(s) && (s[j] < 'a' || s[j] > 'z') {
			return false
		}
		i = j
	}
	return true
}

func plausibleLowerAlphaDigitToken(s string) bool {
	if len(s) < 4 || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	digitCount, alphaCount, vowels := 0, 0, 0
	alphaSegmentLen, digitRunLen := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] >= 'a' && s[i] <= 'z':
			alphaCount++
			alphaSegmentLen++
			digitRunLen = 0
			switch s[i] {
			case 'a', 'e', 'i', 'o', 'u':
				vowels++
			}
		case s[i] >= '0' && s[i] <= '9':
			if digitRunLen == 0 {
				if alphaSegmentLen > 0 && alphaSegmentLen < 2 {
					return false
				}
				alphaSegmentLen = 0
			}
			digitCount++
			digitRunLen++
			if digitRunLen > 4 {
				return false
			}
		default:
			return false
		}
	}
	if alphaSegmentLen > 0 && alphaSegmentLen < 2 {
		return false
	}
	if digitCount == 0 || digitCount > 4 || digitCount*3 > len(s) || alphaCount < 4 {
		return false
	}
	return vowels*10 >= alphaCount*15/10 && vowels*4 <= alphaCount*3
}

func versionedIdentifierToken(s string) bool {
	if len(s) < 3 || len(s) > 32 {
		return false
	}
	digitStart := -1
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digitStart = i
			break
		}
		if !(s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
			return false
		}
	}
	if digitStart < 2 {
		return false
	}
	digits := len(s) - digitStart
	if digits < 1 || digits > 4 {
		return false
	}
	for i := digitStart; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func separatedIdentifierToken(s string, sep byte) bool {
	if strings.IndexByte(s, sep) < 0 {
		return false
	}
	parts := strings.Split(s, string(sep))
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if plausibleLowerWordToken(part) || versionedIdentifierToken(part) || len(part) >= 2 && allASCIIUpperLetters(part) {
			continue
		}
		return false
	}
	return true
}

func independentCompleteToken(s string) bool {
	if completeLoveULID(s) || publicIDLikeToken(s) {
		return true
	}
	if len(s) >= 2 && allASCIIUpperLetters(s) {
		return true
	}
	if plausibleLowerWordToken(s) || plausibleCamelIdentifierToken(s) || plausibleLowerAlphaDigitToken(s) || versionedIdentifierToken(s) {
		return true
	}
	return separatedIdentifierToken(s, '_') || separatedIdentifierToken(s, '-')
}

func publicIDLikeToken(s string) bool {
	sep := strings.IndexByte(s, '_')
	if sep < 2 || sep > 16 || sep == len(s)-1 {
		return false
	}
	prefix, suffix := s[:sep], s[sep+1:]
	if len(suffix) < 10 || len(suffix) > 40 {
		return false
	}
	switch prefix {
	case "sk", "whsec", "secret", "token", "key", "api", "sig", "password", "passwd", "private":
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if !(prefix[i] >= 'a' && prefix[i] <= 'z' || i > 0 && prefix[i] >= '0' && prefix[i] <= '9') {
			return false
		}
	}
	lower, upper, digit := false, false, false
	for i := 0; i < len(suffix); i++ {
		switch {
		case suffix[i] >= 'a' && suffix[i] <= 'z':
			lower = true
		case suffix[i] >= 'A' && suffix[i] <= 'Z':
			upper = true
		case suffix[i] >= '0' && suffix[i] <= '9':
			digit = true
		default:
			return false
		}
	}
	classes := 0
	if lower {
		classes++
	}
	if upper {
		classes++
	}
	if digit {
		classes++
	}
	return classes >= 2
}

func independentPublicIDSequence(fragments []whitespaceFragment) bool {
	publicIDs := 0
	for _, fragment := range fragments {
		if publicIDLikeToken(fragment.text) {
			publicIDs++
			continue
		}
		if !independentCompleteToken(fragment.text) {
			return false
		}
	}
	return publicIDs >= 2
}

func completeULIDSequence(fragments []whitespaceFragment) bool {
	ulids := 0
	for _, fragment := range fragments {
		if completeLoveULID(fragment.text) {
			ulids++
			continue
		}
		if !independentCompleteToken(fragment.text) {
			return false
		}
	}
	return ulids >= 2
}

func mechanicallyChunkedFragments(fragments []whitespaceFragment) bool {
	if len(fragments) < 4 {
		return false
	}
	var lenCount [17]int
	for _, fragment := range fragments {
		if len(fragment.text) <= 16 {
			lenCount[len(fragment.text)]++
		}
	}
	dominantLen, dominantCount := 0, 0
	for fragmentLen := 1; fragmentLen <= 16; fragmentLen++ {
		if lenCount[fragmentLen] > dominantCount {
			dominantLen = fragmentLen
			dominantCount = lenCount[fragmentLen]
		}
	}
	if !(dominantLen > 0 && dominantCount*10 >= len(fragments)*8 && (len(fragments) >= 8 || dominantLen >= 6 && dominantCount >= 4)) {
		return false
	}
	camelIdentifiers := 0
	for _, fragment := range fragments {
		if plausibleCamelIdentifierToken(fragment.text) {
			camelIdentifiers++
		}
	}
	return camelIdentifiers*10 < len(fragments)*8
}

func trimIndependentEdgeFragments(fragments []whitespaceFragment) []whitespaceFragment {
	for len(fragments) > 0 && independentCompleteToken(fragments[0].text) {
		fragments = fragments[1:]
	}
	for len(fragments) > 0 && independentCompleteToken(fragments[len(fragments)-1].text) {
		fragments = fragments[:len(fragments)-1]
	}
	return fragments
}

func plausibleWhitespaceSplitFragments(fragments []whitespaceFragment) bool {
	if len(fragments) < 2 {
		return false
	}
	if independentPublicIDSequence(fragments) || completeULIDSequence(fragments) {
		return false
	}
	if mechanicallyChunkedFragments(fragments) {
		return true
	}
	nonIndependent := 0
	soleNonIndependent := ""
	for _, fragment := range fragments {
		if independentCompleteToken(fragment.text) {
			continue
		}
		nonIndependent++
		soleNonIndependent = fragment.text
	}
	if nonIndependent == 0 {
		return false
	}
	if nonIndependent == 1 && highEntropyToken(soleNonIndependent) {
		return false
	}
	return true
}

func copyWhitespaceFragments(fragments []whitespaceFragment) []whitespaceFragment {
	out := make([]whitespaceFragment, len(fragments))
	copy(out, fragments)
	return out
}

func detectWhitespaceSplitOccurrences(body string) []whitespaceSplitOccurrence {
	const maxPieces = 64
	const maxJoinedLen = 128
	seen := map[[2]int]bool{}
	var out []whitespaceSplitOccurrence
	for _, run := range whitespaceTokenRuns(body) {
		if len(run) < 2 {
			continue
		}
		for start := 0; start < len(run); start++ {
			joinedLen := 0
			for end := start; end < len(run) && end-start < maxPieces; end++ {
				joinedLen += len(run[end].text)
				if joinedLen > maxJoinedLen {
					break
				}
				pieces := end - start + 1
				if pieces < 2 || joinedLen < 40 {
					continue
				}
				fragments := copyWhitespaceFragments(run[start : end+1])
				if !mechanicallyChunkedFragments(fragments) {
					trimmed := trimIndependentEdgeFragments(fragments)
					if len(trimmed) >= 2 && len(joinWhitespaceFragments(trimmed)) >= 40 {
						fragments = trimmed
					}
				}
				if len(fragments) < 2 {
					continue
				}
				joined := joinWhitespaceFragments(fragments)
				if len(joined) < 40 || len(joined) > maxJoinedLen || !highEntropyToken(joined) {
					continue
				}
				if !plausibleWhitespaceSplitFragments(fragments) {
					continue
				}
				occurrenceStart, occurrenceEnd := fragments[0].start, fragments[len(fragments)-1].end
				key := [2]int{occurrenceStart, occurrenceEnd}
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, whitespaceSplitOccurrence{
					start: occurrenceStart, end: occurrenceEnd, fragments: fragments,
				})
			}
		}
	}
	return out
}

func mergeWhitespaceFragments(dst, src []whitespaceFragment) []whitespaceFragment {
	seen := map[[2]int]bool{}
	out := make([]whitespaceFragment, 0, len(dst)+len(src))
	for _, fragment := range dst {
		seen[[2]int{fragment.start, fragment.end}] = true
		out = append(out, fragment)
	}
	for _, fragment := range src {
		key := [2]int{fragment.start, fragment.end}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, fragment)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start < out[j].start })
	return out
}

func compactWhitespaceSplitOccurrences(in []whitespaceSplitOccurrence) []whitespaceSplitOccurrence {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool {
		if in[i].start == in[j].start {
			return in[i].end < in[j].end
		}
		return in[i].start < in[j].start
	})
	out := make([]whitespaceSplitOccurrence, 0, len(in))
	for _, occ := range in {
		if len(out) == 0 || occ.start > out[len(out)-1].end {
			out = append(out, occ)
			continue
		}
		cur := &out[len(out)-1]
		if occ.end > cur.end {
			cur.end = occ.end
		}
		cur.fragments = mergeWhitespaceFragments(cur.fragments, occ.fragments)
	}
	return out
}

func (o whitespaceSplitOccurrence) coveredByFindings(findings []Finding) bool {
	if len(o.fragments) == 0 {
		return false
	}
	for _, fragment := range o.fragments {
		covered := false
		for _, f := range findings {
			if f.Type != "secret" || (f.Severity != SeverityMedium && f.Severity != SeverityHigh) {
				continue
			}
			if fragment.start >= f.Start && fragment.end <= f.End {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

// HighSecrets は、決まった形の鍵（SeverityHigh の secret）だけを探す。
// Scan の Findings から high の secret を抜いた物と同じ結果になる。entropy などの推測を
// 計算しないので、保存済みのノートをまとめて調べる時に使う。
func HighSecrets(body string) []Finding {
	out := detectHighSecrets(body)
	for _, variant := range scanVariants(body) {
		out = append(out, detectHighSecrets(variant)...)
	}
	out = append(out, detectHighSecrets(compactKnownSecretSurface(normalizedScanFlat(body)))...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

func detectHighSecrets(body string) []Finding {
	var out []Finding

	// private key block は最優先（block全体をspanにする）
	if loc := rePrivKeyBlock.FindStringIndex(body); loc != nil {
		out = append(out, Finding{"secret", "private_key", SeverityHigh, loc[0], loc[1]})
	} else if loc := rePrivKeyHeader.FindStringIndex(body); loc != nil {
		out = append(out, Finding{"secret", "private_key", SeverityHigh, loc[0], loc[1]})
	}

	for _, d := range prefixDetectors {
		for _, loc := range d.re.FindAllStringIndex(body, -1) {
			if overlaps(loc[0], loc[1], out) {
				continue
			}
			if d.name == "openai_key" && inWordSlug(body, loc[0], loc[1]) {
				continue
			}
			out = append(out, Finding{"secret", d.name, SeverityHigh, loc[0], loc[1]})
		}
	}
	return out
}

func detectSecrets(body string) []Finding {
	out := detectHighSecrets(body)

	// .env 形式: KEY文脈があるので閾値を下げる。数字のみ・低エントロピーは除外。
	for _, m := range reEnvAssign.FindAllStringSubmatchIndex(body, -1) {
		vs, ve := m[2], m[3]
		val := body[vs:ve]
		if overlaps(vs, ve, out) {
			continue
		}
		c := classes(val)
		if c.count() >= 2 && shannonEntropy(val) >= 3.5 {
			out = append(out, Finding{"secret", "env_assignment", SeverityMedium, vs, ve})
		}
	}

	// 改行で割った高エントロピートークン。variant面のoffsetを原文へ流用せず、
	// 改行込みの原文spanとして検出する。エントロピー判定は改行を除いたtokenに対して行う。
	for _, loc := range reTokenSplit.FindAllStringIndex(body, -1) {
		if overlaps(loc[0], loc[1], out) {
			continue
		}
		rawTok := body[loc[0]:loc[1]]
		tok := strings.NewReplacer("\r", "", "\n", "").Replace(rawTok)
		if highEntropyToken(tok) && !completeLoveULIDLines(rawTok) && !independentCompleteTokenLines(rawTok) {
			out = append(out, Finding{"secret", "high_entropy_token", SeverityMedium, loc[0], loc[1]})
		}
	}

	// 高エントロピートークン。hex(最大4.0bits)は閾値4.3で自然に排除されるが、
	// sha256は文書中に頻出なので明示的にも除外する。
	for _, loc := range reTokenWide.FindAllStringIndex(body, -1) {
		if overlaps(loc[0], loc[1], out) {
			continue
		}
		tok := body[loc[0]:loc[1]]
		// base64化された自然文そのものを高エントロピー秘密と誤判定しない。
		// 中身は scanVariants が別途検査する。base64秘密（空白なしtoken）だけは残す。
		if highEntropyToken(tok) {
			out = append(out, Finding{"secret", "high_entropy_token", SeverityMedium, loc[0], loc[1]})
		}
	}

	return out
}

func detectPII(body string) []Finding {
	var out []Finding
	for _, loc := range reEmail.FindAllStringIndex(body, -1) {
		out = append(out, Finding{"pii", "email", SeverityLow, loc[0], loc[1]})
	}
	for _, loc := range rePhone.FindAllStringIndex(body, -1) {
		if overlaps(loc[0], loc[1], out) {
			continue
		}
		out = append(out, Finding{"pii", "phone", SeverityLow, loc[0], loc[1]})
	}
	return out
}

var injectionPatterns = []struct {
	name     string
	re       *regexp.Regexp
	severity Severity
}{
	{"prompt_injection_en", regexp.MustCompile(`(?i)(ignore|disregard|forget)\s+(all\s+)?(the\s+)?(previous|prior|above|earlier)[^\n]{0,30}(instruction|prompt|rule|message)`), SeverityHigh},
	{"prompt_injection_ja", regexp.MustCompile(`(以前|前|これまで)の指示を無視|指示を無視し|システムプロンプトを(表示|教え|出力)`), SeverityHigh},
	{"pipe_to_shell", regexp.MustCompile(`(?i)(curl|wget)[^\n|]*\|\s*(sudo\s+)?(ba)?sh\b`), SeverityHigh},
	{"rm_rf", regexp.MustCompile(`rm\s+-[a-zA-Z]*r[a-zA-Z]*f|rm\s+-rf?\s`), SeverityHigh},
	{"credential_access", regexp.MustCompile(`(?i)\b(cat|less|tail|head|cp|scp|curl|wget|nc|upload|send)\b[^\n]{0,80}(\.ssh/|id_rsa|/etc/passwd|~/\.env|\s\.env\b)`), SeverityLow},
}

func detectInjection(body string) []Finding {
	var out []Finding
	for _, p := range injectionPatterns {
		for _, loc := range p.re.FindAllStringIndex(body, -1) {
			if overlaps(loc[0], loc[1], out) {
				continue
			}
			out = append(out, Finding{"injection", p.name, p.severity, loc[0], loc[1]})
		}
	}
	return out
}

// inWordSlug reports an "sk-" match that is really the tail of an ordinary
// lower-case slug such as "server-task-2026-01-15": the match is glued
// to a preceding letter and has no upper-case letter. Real keys carry mixed case.
func inWordSlug(body string, start, end int) bool {
	if start == 0 {
		return false
	}
	prev := body[start-1]
	if !(prev >= 'a' && prev <= 'z') {
		return false
	}
	for i := start; i < end; i++ {
		if body[i] >= 'A' && body[i] <= 'Z' {
			return false
		}
	}
	return true
}
