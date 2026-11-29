package worklog

import (
	"context"
	"strings"
	"testing"

	"github.com/404-nan/lovemachine/internal/scan"
)

const p5fix5ClassRunSecret = "96ipbNClSh" + "VP4wY4for9" + "duMl7JRU7B" + "T4dK4bLqtA" + "ml2"
const p5fix5ClassRunSplit = "96 ipb NC lSh VP 4 w Y 4 for 9 du M l 7 JRU 7 BT 4 d K 4 b L qt A ml 2"
const p5fix5DigitIsolatedSecret = "1u33xtplpf" + "t75v2seh60" + "kvj50ce9uv" + "w53efr4edt" + "2sywb3wk"
const p5fix5DigitIsolatedSplit = "1 u 3 3 xtpl pft 7 5 v 2 seh 6 0 kvj 5 0 ce 9 uvw 5 3 efr 4 edt 2 sywb 3 wk"

func requireP5Fix5StoredBody(t *testing.T, body, want string) (scan.Status, string) {
	t.Helper()
	w, _, sess := setup(t)
	res, err := w.CaptureNote(context.Background(), captureInput(sess, "note", body))
	if err != nil {
		t.Fatal(err)
	}
	obj, err := w.loadNoteObject(context.Background(), res.EventID)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Body != want {
		t.Fatalf("stored body=%q, want %q", obj.Body, want)
	}
	return scan.Status(res.ScanStatus), obj.Body
}

func TestP5Fix5NonUniformWhitespaceSplitSecretsFullyRedactStoredBody(t *testing.T) {
	cases := map[string]struct {
		split  string
		secret string
	}{
		"class_run_nonuniform": {p5fix5ClassRunSplit, p5fix5ClassRunSecret},
		"digit_isolation":      {p5fix5DigitIsolatedSplit, p5fix5DigitIsolatedSecret},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			body := "note\n" + tc.split + "\nend"
			status, stored := requireP5Fix5StoredBody(t, body, "[REDACTED:unmappable_secret]")
			if status != scan.StatusRedacted {
				t.Fatalf("scan_status=%q, want redacted", status)
			}
			if strings.Contains(stored, tc.secret) {
				t.Fatalf("stored body leaks secret: %q", stored)
			}
		})
	}
}

func TestP5Fix5NormalAndNonUniformSplitCopiesFullyRedactStoredBody(t *testing.T) {
	body := "通常形 " + p5fix5ClassRunSecret + " 。分割形 " + p5fix5ClassRunSplit
	status, stored := requireP5Fix5StoredBody(t, body, "[REDACTED:unmappable_secret]")
	if status != scan.StatusRedacted {
		t.Fatalf("scan_status=%q, want redacted", status)
	}
	if strings.Contains(stored, p5fix5ClassRunSecret) {
		t.Fatalf("stored body leaks secret copy: %q", stored)
	}
}

func TestP5Fix5ShortFragmentsBeforeLongRunFullyRedactStoredBody(t *testing.T) {
	body := "A 7x Q 9m Z 2L p V4sD8fG6hJ0kLmN5vXz2QwE8rT4yU7iO3bN6xC8V"
	status, stored := requireP5Fix5StoredBody(t, body, "[REDACTED:unmappable_secret]")
	if status != scan.StatusRedacted {
		t.Fatalf("scan_status=%q, want redacted", status)
	}
	if strings.Contains(stored, "A 7x Q 9m Z 2L p") {
		t.Fatalf("stored body keeps short prefix fragments: %q", stored)
	}
}

func TestP5Fix5TwoPieceSplitWithWordLikeEdgeFullyRedactsStoredBody(t *testing.T) {
	secret := "abcdefA7xQ" + "9mZ2LpV4sD" + "8fG6hJ0kLm" + "N5vXz2QwEr"
	body := secret[:6] + " " + secret[6:]
	status, stored := requireP5Fix5StoredBody(t, body, "[REDACTED:unmappable_secret]")
	if status != scan.StatusRedacted {
		t.Fatalf("scan_status=%q, want redacted", status)
	}
	if strings.Contains(stored, secret) {
		t.Fatalf("stored body leaks secret: %q", stored)
	}
}

func TestP5Fix5IndependentTechnicalTokensKeepStoredBody(t *testing.T) {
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
			status, stored := requireP5Fix5StoredBody(t, body, body)
			if status != scan.StatusClean {
				t.Fatalf("scan_status=%q, want clean", status)
			}
			if stored != body {
				t.Fatalf("stored body must keep independent technical tokens, got %q", stored)
			}
		})
	}
}
