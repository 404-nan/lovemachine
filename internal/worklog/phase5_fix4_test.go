package worklog

import (
	"context"
	"strings"
	"testing"

	"github.com/404-nan/lovemachine/internal/scan"
)

func p5fix4OneCharSplit(s string) string {
	return strings.Join(strings.Split(s, ""), " ")
}

func TestP5Fix4WhitespaceSplitSecretFullyRedactsStoredBody(t *testing.T) {
	secret := "96ipbNClSh" + "VP4wY4for9" + "duMl7JRU7B" + "T4dK4bLqtA" + "ml2"
	cases := map[string]string{
		"one_char_space": p5fix4OneCharSplit(secret),
		"lowercase_only_fragment": secret[:16] + " " +
			secret[16:19] + " " + secret[19:],
		"mixed_space_tab_unicode_space": secret[:4] + " " +
			secret[4:16] + "\t" + secret[16:19] + "\u3000" + secret[19:],
	}
	for name, separated := range cases {
		t.Run(name, func(t *testing.T) {
			w, _, sess := setup(t)
			body := "note\n" + separated + "\nend"
			res, err := w.CaptureNote(context.Background(), captureInput(sess, "note", body))
			if err != nil {
				t.Fatal(err)
			}
			if res.ScanStatus != scan.StatusRedacted {
				t.Fatalf("scan_status=%q, want redacted", res.ScanStatus)
			}
			obj, err := w.loadNoteObject(context.Background(), res.EventID)
			if err != nil {
				t.Fatal(err)
			}
			if obj.Body != "[REDACTED:unmappable_secret]" {
				t.Fatalf("stored body must be fully redacted, got %q", obj.Body)
			}
			if strings.Contains(obj.Body, secret[:4]) || strings.Contains(obj.Body, secret[len(secret)-4:]) {
				t.Fatalf("stored body leaks split secret edge: %q", obj.Body)
			}
		})
	}
}

func TestP5Fix4NormalAndSplitCopiesOfSameSecretFullyRedactStoredBody(t *testing.T) {
	w, _, sess := setup(t)
	secret := "96ipbNClSh" + "VP4wY4for9" + "duMl7JRU7B" + "T4dK4bLqtA" + "ml2"
	split := secret[:4] + " \t " + secret[4:]
	body := "prefix (" + secret + ") middle\n" + split + " suffix"
	res, err := w.CaptureNote(context.Background(), captureInput(sess, "note", body))
	if err != nil {
		t.Fatal(err)
	}
	if res.ScanStatus != scan.StatusRedacted {
		t.Fatalf("scan_status=%q, want redacted", res.ScanStatus)
	}
	obj, err := w.loadNoteObject(context.Background(), res.EventID)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Body != "[REDACTED:unmappable_secret]" {
		t.Fatalf("stored body must be fully redacted, got %q", obj.Body)
	}
	if strings.Contains(obj.Body, secret[:4]) || strings.Contains(obj.Body, secret[len(secret)-4:]) {
		t.Fatalf("stored body leaks secret copy: %q", obj.Body)
	}
}

func TestP5Fix4AdjacentULIDsKeepStoredBody(t *testing.T) {
	id1 := "06H2DFT900DAQE9P9PFPZZK1NC"
	id2 := "06H2DFT90565982JMG97FMXMMG"
	cases := map[string]string{
		"space_separated":   "handoff events " + id1 + " " + id2 + " done",
		"newline_separated": id1 + "\n" + id2,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			w, _, sess := setup(t)
			res, err := w.CaptureNote(context.Background(), captureInput(sess, "note", body))
			if err != nil {
				t.Fatal(err)
			}
			if res.ScanStatus != scan.StatusClean {
				t.Fatalf("scan_status=%q, want clean", res.ScanStatus)
			}
			obj, err := w.loadNoteObject(context.Background(), res.EventID)
			if err != nil {
				t.Fatal(err)
			}
			if obj.Body != body {
				t.Fatalf("stored body must keep adjacent ULIDs, got %q", obj.Body)
			}
		})
	}
}
