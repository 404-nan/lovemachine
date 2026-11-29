package scan

import (
	"strings"
	"testing"
)

const p5fix5ClassRunSecret = "96ipbNClSh" + "VP4wY4for9" + "duMl7JRU7B" + "T4dK4bLqtA" + "ml2"
const p5fix5ClassRunSplit = "96 ipb NC lSh VP 4 w Y 4 for 9 du M l 7 JRU 7 BT 4 d K 4 b L qt A ml 2"
const p5fix5DigitIsolatedSecret = "1u33xtplpf" + "t75v2seh60" + "kvj50ce9uv" + "w53efr4edt" + "2sywb3wk"
const p5fix5DigitIsolatedSplit = "1 u 3 3 xtpl pft 7 5 v 2 seh 6 0 kvj 5 0 ce 9 uvw 5 3 efr 4 edt 2 sywb 3 wk"

func requireP5Fix5FullyRedacted(t *testing.T, body, secret string) {
	t.Helper()
	r := Scan(body)
	if r.Status != StatusRedacted {
		t.Fatalf("status=%q findings=%v, want redacted", r.Status, r.Findings)
	}
	if r.RedactedBody != "[REDACTED:unmappable_secret]" {
		t.Fatalf("split secret must fully redact body, got %q", r.RedactedBody)
	}
	compact := strings.Join(strings.Fields(body), "")
	if strings.Contains(r.RedactedBody, secret) || strings.Contains(r.RedactedBody, compact) {
		t.Fatalf("redacted body leaks secret material: %q", r.RedactedBody)
	}
}

func TestP5Fix5NonUniformWhitespaceSplitSecretsFullyRedactBody(t *testing.T) {
	cases := map[string]struct {
		split  string
		secret string
	}{
		"class_run_nonuniform": {p5fix5ClassRunSplit, p5fix5ClassRunSecret},
		"digit_isolation":      {p5fix5DigitIsolatedSplit, p5fix5DigitIsolatedSecret},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			requireP5Fix5FullyRedacted(t, "note\n"+tc.split+"\nend", tc.secret)
		})
	}
}

func TestP5Fix5NormalAndNonUniformSplitCopiesFullyRedactBody(t *testing.T) {
	body := "通常形 " + p5fix5ClassRunSecret + " 。分割形 " + p5fix5ClassRunSplit
	requireP5Fix5FullyRedacted(t, body, p5fix5ClassRunSecret)
}

func TestP5Fix5ShortFragmentsBeforeLongRunFullyRedactBody(t *testing.T) {
	body := "A 7x Q 9m Z 2L p V4sD8fG6hJ0kLmN5vXz2QwE8rT4yU7iO3bN6xC8V"
	secret := "A7xQ9mZ2Lp" + "V4sD8fG6hJ" + "0kLmN5vXz2" + "QwE8rT4yU7" + "iO3bN6xC8V"
	requireP5Fix5FullyRedacted(t, body, secret)
	if strings.Contains(Scan(body).RedactedBody, "A 7x Q 9m Z 2L p") {
		t.Fatal("redacted body keeps short prefix fragments")
	}
}

func TestP5Fix5TwoPieceSplitWithWordLikeEdgeFullyRedactsBody(t *testing.T) {
	secret := "abcdefA7xQ" + "9mZ2LpV4sD" + "8fG6hJ0kLm" + "N5vXz2QwEr"
	body := secret[:6] + " " + secret[6:]
	requireP5Fix5FullyRedacted(t, body, secret)
}

func TestP5Fix5IndependentTechnicalTokensStayClean(t *testing.T) {
	id1 := "06H2DFT900DAQE9P9PFPZZK1NC"
	id2 := "06H2DFT90565982JMG97FMXMMG"
	id3 := "06H2DFT90A5R44MQECDHKVJFRD"
	cases := map[string]string{
		"camelcase_identifier_list": "scan.Scan CaptureNote StatusRedacted RedactedBody whitespaceSplitOccurrence usefulWhitespaceFragment highEntropyToken completeLoveULID canonicalSecretCounts filterIndependentULIDVariantSecrets",
		"public_id_sequence":        "operation ids acct_1QaBcDeFgHiJkLmNoPqR ch_2ZxYvUtSrQpOnMlKdJi done",
		"single_public_id":          "operation ids acct_1QaBcDeFgHiJkLmNoPqR done",
		"newline_public_ids":        "acct_1QaBcDeFgHiJkLmNoPqR\nch_2ZxYvUtSrQpOnMlKdJi",
		"digit_identifier_list":     "sha256hex appendEventTxID rawNoteObjects normalizedHash simhash64 ScanStatus StatusRedacted whitespaceSplitOccurrences completeLoveULID filterIndependentULIDVariantSecrets",
		"uniform_camel_identifiers": "AlphaZqxVwRe BravoJxyQeUi DeltaXyloQaP EchoZebraJwS",
		"two_ulids":                 "handoff events " + id1 + " " + id2 + " done",
		"three_ulids":               "handoff events " + id1 + " " + id2 + "\n" + id3 + " done",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			r := Scan(body)
			if r.Status != StatusClean {
				t.Fatalf("status=%q findings=%v, want clean", r.Status, r.Findings)
			}
			if r.RedactedBody != body {
				t.Fatalf("clean technical body must not be rewritten, got %q", r.RedactedBody)
			}
		})
	}
}
