package scan

import (
	"fmt"
	"strings"
	"testing"
)

func p5fix4OneCharSplit(s string) string {
	return strings.Join(strings.Split(s, ""), " ")
}

func p5fix4ChunkSplit(s string, size int) string {
	parts := make([]string, 0, len(s)/size+1)
	for len(s) > size {
		parts = append(parts, s[:size])
		s = s[size:]
	}
	return strings.Join(append(parts, s), " ")
}

func TestP5Fix4WhitespaceSplitSecretFullyRedactsBody(t *testing.T) {
	secret := "96ipbNClSh" + "VP4wY4for9" + "duMl7JRU7B" + "T4dK4bLqtA" + "ml2"
	cases := map[string]string{
		"one_char_space":    p5fix4OneCharSplit(secret),
		"three_char_chunks": p5fix4ChunkSplit(secret, 3),
		"lowercase_only_fragment": secret[:16] + " " +
			secret[16:19] + " " + secret[19:],
		"mixed_space_tab_unicode_space": secret[:4] + " " +
			secret[4:16] + "\t" + secret[16:19] + "\u3000" + secret[19:],
	}
	for name, separated := range cases {
		t.Run(name, func(t *testing.T) {
			body := "note\n" + separated + "\nend"
			r := Scan(body)
			if r.Status != StatusRedacted {
				t.Fatalf("status=%q findings=%v, want redacted", r.Status, r.Findings)
			}
			if r.RedactedBody != "[REDACTED:unmappable_secret]" {
				t.Fatalf("split secret must fully redact body, got %q", r.RedactedBody)
			}
			if strings.Contains(r.RedactedBody, secret[:4]) || strings.Contains(r.RedactedBody, secret[len(secret)-4:]) {
				t.Fatalf("redacted body leaks split secret edge: %q", r.RedactedBody)
			}
		})
	}
}

func TestP5Fix4UniformLowercaseDigitChunksFullyRedactBody(t *testing.T) {
	secret := "abcdefghijklmnopqrstuvwxyzabcdefghijklmnopq123"
	for _, size := range []int{3, 10} {
		t.Run(fmt.Sprintf("chunk_size_%d", size), func(t *testing.T) {
			body := "note\n" + p5fix4ChunkSplit(secret, size) + "\nend"
			r := Scan(body)
			if r.Status != StatusRedacted {
				t.Fatalf("status=%q findings=%v, want redacted", r.Status, r.Findings)
			}
			if r.RedactedBody != "[REDACTED:unmappable_secret]" {
				t.Fatalf("uniform lowercase+digit chunks must fully redact body, got %q", r.RedactedBody)
			}
		})
	}
}

func TestP5Fix4NormalAndSplitCopiesOfSameSecretFullyRedactBody(t *testing.T) {
	secret := "96ipbNClSh" + "VP4wY4for9" + "duMl7JRU7B" + "T4dK4bLqtA" + "ml2"
	split := secret[:4] + " \t " + secret[4:]
	body := "prefix (" + secret + ") middle\n" + split + " suffix"
	r := Scan(body)
	if r.Status != StatusRedacted {
		t.Fatalf("status=%q findings=%v, want redacted", r.Status, r.Findings)
	}
	if r.RedactedBody != "[REDACTED:unmappable_secret]" {
		t.Fatalf("same normal+split secret copies must fully redact body, got %q", r.RedactedBody)
	}
	if strings.Contains(r.RedactedBody, secret[:4]) || strings.Contains(r.RedactedBody, secret[len(secret)-4:]) {
		t.Fatalf("redacted body leaks secret copy: %q", r.RedactedBody)
	}
}

func TestP5Fix4AdjacentULIDsAreNotSecretFragments(t *testing.T) {
	id1 := "06H2DFT900DAQE9P9PFPZZK1NC"
	id2 := "06H2DFT90565982JMG97FMXMMG"
	cases := map[string]string{
		"space_separated":   "handoff events " + id1 + " " + id2 + " done",
		"newline_separated": id1 + "\n" + id2,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			r := Scan(body)
			if r.Status != StatusClean {
				t.Fatalf("status=%q findings=%v, want clean", r.Status, r.Findings)
			}
			if r.RedactedBody != body {
				t.Fatalf("clean ULID body must not be rewritten, got %q", r.RedactedBody)
			}
		})
	}
}
