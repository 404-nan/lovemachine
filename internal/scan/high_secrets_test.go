package scan

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

// HighSecrets は、Scan の結果から high の secret だけを抜いた物と、名前も件数も同じでなければならない。
func TestHighSecretsMatchesScan(t *testing.T) {
	a := strings.Repeat("aB3dE6gH9", 5)
	keys := []string{
		"sk-" + a, "github_pat_" + a, "ghp_" + a, "xoxb-" + a, "xapp-" + a, "gho_" + a, "ghs_" + a, "AIza" + a[:35],
		"glpat-" + a, "npm_" + a, "123456789:" + a, "https://hooks.slack.com/services/T12345678/B12345678/" + a,
		"sk_live_" + a, "AKIA" + "ABCDEFGHIJKLMNOP", a[:24] + "." + a[:6] + "." + a[:30], "eyJ" + a + "." + a + "." + a,
		"-----BEGIN RSA " + "PRIVATE KEY-----\n" + a + "\n-----END RSA " + "PRIVATE KEY-----",
		"-----BEGIN " + "PRIVATE KEY-----", "task-" + strings.Repeat("abc-", 10), "TOKEN=" + a, a, "ただの文。",
	}
	hits := 0
	for _, k := range keys {
		mid := len(k) / 2
		wide := strings.Map(func(r rune) rune {
			if r > ' ' && r < 127 {
				return r + 0xFEE0
			}
			return r
		}, k)
		percent := ""
		for i := 0; i < len(k); i++ {
			percent += "%" + hex.EncodeToString([]byte{k[i]})
		}
		for _, form := range []string{
			k, wide, k[:mid] + "\n" + k[mid:], k[:mid] + "\u200b" + k[mid:], k[:mid] + " " + k[mid:], k[:mid] + "。" + k[mid:],
			base64.StdEncoding.EncodeToString([]byte(k)), hex.EncodeToString([]byte(k)), percent, k + "\n文\n" + k,
		} {
			body := "前の文 " + form + " 後の文\n"
			want, got := map[string]int{}, map[string]int{}
			for _, f := range Scan(body).Findings {
				if f.Type == "secret" && f.Severity == SeverityHigh {
					want[f.Name]++
					hits++
				}
			}
			for _, f := range HighSecrets(body) {
				got[f.Name]++
			}
			if len(want) != len(got) {
				t.Fatalf("%q: Scan %v, HighSecrets %v", body, want, got)
			}
			for name, n := range want {
				if got[name] != n {
					t.Fatalf("%q: Scan %v, HighSecrets %v", body, want, got)
				}
			}
		}
	}
	if hits < 100 {
		t.Fatalf("鍵の見本が効いていない: %d", hits)
	}
}
