package scan

import "testing"

func TestP5InvNewlineSplitSecretRejected(t *testing.T) {
	body := fakeOpenAIKey[:12] + "\n" + fakeOpenAIKey[12:]
	r := Scan(body)
	if r.Status != StatusRejected {
		t.Fatalf("newline-split high-confidence secret: status=%q findings=%v; want rejected", r.Status, r.Findings)
	}
}
