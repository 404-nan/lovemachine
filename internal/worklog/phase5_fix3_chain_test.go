package worklog

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/404-nan/lovemachine/internal/store"
)

func TestP5Fix3DirectValidToRejected(t *testing.T) {
	w, _, sess := setup(t)
	ce := clientJSON(t, "task.started", `{"task_id":"t-fix3-validto","title":"x"}`, `[]`)
	ce.ValidTo = float64(123)
	if _, err := w.AppendEvent(context.Background(), appendInput(sess, ScopeAgent, ce)); err == nil || !strings.Contains(err.Error(), "valid_to") {
		t.Fatalf("direct kernel valid_to must be rejected: %v", err)
	}
}

func TestP5Fix3UnsupportedVersionWithV1HashRejected(t *testing.T) {
	w, _, sess := setup(t)
	ctx := context.Background()
	if _, err := w.CaptureNote(ctx, captureInput(sess, "note", "version probe base")); err != nil {
		t.Fatal(err)
	}
	var prev string
	var maxSeq, count int64
	if err := w.db.QueryRowContext(ctx, `SELECT hash, seq FROM work_events ORDER BY seq DESC LIMIT 1`).Scan(&prev, &maxSeq); err != nil {
		t.Fatal(err)
	}
	if err := w.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	payloadJSON := `{"task_id":"t-fix3-version","summary":"x"}`
	eventID := fmt.Sprintf("01FIX3V1HASH%08d", maxSeq+1)
	canonical, err := json.Marshal(canonicalEvent{
		EventID: eventID, Ts: 2, Project: "love-machine", Identity: sess.Identity, SessionID: sess.SessionID,
		Type: "task.progress", Kind: "progress", Payload: json.RawMessage(payloadJSON),
		Refs: []string{}, DerivedFrom: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := store.ChainHash(prev, canonical)
	if _, err := w.db.ExecContext(ctx, `INSERT INTO work_events
		(event_id, ts, project, identity, session_id, type, kind, payload_json, refs_json, derived_from_json,
		 prev_hash, hash, valid_from, valid_to, trust_tier, tainted, canonical_version)
		VALUES (?,?,?,?,?,?,?,?, '[]', '[]', ?, ?, NULL, NULL, 'untrusted', 0, 3)`,
		eventID, 2, "love-machine", sess.Identity, sess.SessionID, "task.progress", "progress", payloadJSON, prev, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.ExecContext(ctx, `INSERT INTO worklog_chain_anchor (event_seq, chain_count, head_hash, created_at) VALUES (?,?,?,1)`, maxSeq+1, count+1, hash); err != nil {
		t.Fatal(err)
	}
	err = w.VerifyChain(ctx)
	if err == nil || !strings.Contains(err.Error(), "unsupported canonical_version") {
		t.Fatalf("canonical_version 3 with v1-valid hash must be rejected as unsupported: %v", err)
	}
}

func TestP5Fix3RawObjectHashMismatchDetected(t *testing.T) {
	w, _, sess := setup(t)
	ctx := context.Background()
	res, err := w.CaptureNote(ctx, captureInput(sess, "note", "object hash probe"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`DROP TRIGGER raw_note_objects_no_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE raw_note_objects SET object_hash='sha256:tampered-object' WHERE event_id=?`, res.EventID); err != nil {
		t.Fatal(err)
	}
	err = w.VerifyChain(ctx)
	if err == nil || !strings.Contains(err.Error(), "object_hash mismatch") {
		t.Fatalf("raw object_hash mismatch must be detected: %v", err)
	}
}
