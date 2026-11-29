package worklog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/404-nan/lovemachine/internal/store"
)

// canonicalV2FromRow は検証用に DB 行から v2 canonical bytes を再構成する。
// worklog.go の canonicalEventV2 struct 宣言順と一致させること。
func canonicalV2FromRow(t *testing.T, db *sql.DB, seq int64) []byte {
	t.Helper()
	var eventID, project, identity, sessionID, actor, typ, kind string
	var ts int64
	var payload, refs, derived string
	var supersedes, redacts, prevHash, hash string
	var validFrom, validTo sql.NullInt64
	var tier string
	var tainted, version int
	err := db.QueryRow(`SELECT event_id, ts, project, identity, session_id, COALESCE(actor_advisory,''), type, kind,
		payload_json, refs_json, derived_from_json, COALESCE(supersedes,''), COALESCE(redacts,''), prev_hash, hash,
		valid_from, valid_to, trust_tier, tainted, canonical_version
		FROM work_events WHERE seq = ?`, seq).Scan(&eventID, &ts, &project, &identity, &sessionID, &actor, &typ, &kind,
		&payload, &refs, &derived, &supersedes, &redacts, &prevHash, &hash, &validFrom, &validTo, &tier, &tainted, &version)
	if err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("expects v2 row, got %d", version)
	}
	var refList, derivedList []string
	if err := json.Unmarshal([]byte(refs), &refList); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(derived), &derivedList); err != nil {
		t.Fatal(err)
	}
	if refList == nil {
		refList = []string{}
	}
	if derivedList == nil {
		derivedList = []string{}
	}
	var vf, vt *int64
	if validFrom.Valid {
		vf = &validFrom.Int64
	}
	if validTo.Valid {
		vt = &validTo.Int64
	}
	canonical, err := json.Marshal(canonicalEventV2{
		SchemaVersion: 2, EventID: eventID, Ts: ts, Project: project, Identity: identity,
		SessionID: sessionID, ActorAdvisory: actor, Type: typ, Kind: kind,
		Payload: json.RawMessage(payload), Refs: refList, DerivedFrom: derivedList,
		Supersedes: supersedes, Redacts: redacts, ValidFrom: vf, ValidTo: vt,
		TrustTier: tier, Tainted: tainted != 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

// #37 修正形: trigger を drop して raw 本文を書き換えると、event chain 内の
// body_sha256 と不一致になり VerifyChain が失敗する。
func TestP5Fix2RawArtifactDigestMismatchDetected(t *testing.T) {
	w, _, sess := setup(t)
	ctx := context.Background()
	res, err := w.CaptureNote(ctx, captureInput(sess, "note", "artifact body"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`DROP TRIGGER raw_note_objects_no_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE raw_note_objects SET body='rewritten' WHERE event_id=?`, res.EventID); err != nil {
		t.Fatal(err)
	}
	err = w.VerifyChain(ctx)
	if err == nil {
		t.Fatal("raw artifact digest mismatch was not detected")
	}
	if !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("verify must fail on body_sha256 mismatch, got: %v", err)
	}
}

// #47 修正形: event表だけを v2 で再計算した中間挿入は、anchor を偽造しない範囲では
// count/head mismatch で検出できる。anchor 表に INSERT できる攻撃者は対象外
// (ADR 0001 の限界。外部 anchor 後に偽 anchor 版へ差し替える)。
func TestP5Fix2RecomputedMiddleInsertionDetectedWhenAnchorNotForged(t *testing.T) {
	w, _, sess := setup(t)
	ctx := context.Background()
	for _, body := range []string{"middle base 1", "middle base 2"} {
		if _, err := w.CaptureNote(ctx, captureInput(sess, "note", body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.VerifyChain(ctx); err != nil {
		t.Fatalf("clean chain: %v", err)
	}
	if _, err := w.db.Exec(`DROP TRIGGER work_events_no_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`UPDATE work_events SET seq = 3 WHERE seq = 2`); err != nil {
		t.Fatal(err)
	}
	var h1 string
	if err := w.db.QueryRow(`SELECT hash FROM work_events WHERE seq = 1`).Scan(&h1); err != nil {
		t.Fatal(err)
	}
	forgedPayload := json.RawMessage(`{"task_id":"forged-middle"}`)
	forgedCanonical, err := json.Marshal(canonicalEventV2{
		SchemaVersion: 2, EventID: "01FORGEDMIDDLE000000000000", Ts: 1, Project: "love-machine",
		Identity: sess.Identity, SessionID: sess.SessionID, ActorAdvisory: "",
		Type: "task.progress", Kind: "progress", Payload: forgedPayload,
		Refs: []string{}, DerivedFrom: []string{}, Supersedes: "", Redacts: "",
		TrustTier: "untrusted", Tainted: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	forgedHash := store.ChainHash(h1, forgedCanonical)
	originalCanonical := canonicalV2FromRow(t, w.db, 3)
	recomputedHash := store.ChainHash(forgedHash, originalCanonical)
	if _, err := w.db.Exec(`UPDATE work_events SET prev_hash = ?, hash = ? WHERE seq = 3`, forgedHash, recomputedHash); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`INSERT INTO work_events
		(seq, event_id, ts, project, identity, session_id, actor_advisory, type, kind,
		 payload_json, refs_json, derived_from_json, supersedes, redacts, prev_hash, hash,
		 valid_from, valid_to, trust_tier, tainted, canonical_version)
		VALUES (2,'01FORGEDMIDDLE000000000000',1,'love-machine',?,?,'','task.progress','progress',
		 ?, '[]','[]',NULL,NULL,?,? ,NULL,NULL,'untrusted',0,2)`,
		sess.Identity, sess.SessionID, string(forgedPayload), h1, forgedHash); err != nil {
		t.Fatal(err)
	}
	if err := w.VerifyChain(ctx); err == nil {
		t.Fatal("recomputed middle insertion was not detected when anchor was not forged")
	}
}

// #48 修正形: 末尾1件だけの削除は anchor mismatch で検出できる。
func TestP5Fix2TailDeletionDetectedWhenAnchorNotForged(t *testing.T) {
	w, _, sess := setup(t)
	ctx := context.Background()
	var lastEventID string
	for _, body := range []string{"tail event 1", "tail event 2"} {
		res, err := w.CaptureNote(ctx, captureInput(sess, "note", body))
		if err != nil {
			t.Fatal(err)
		}
		lastEventID = res.EventID
	}
	for _, q := range []string{`DROP TRIGGER work_events_no_delete`, `DROP TRIGGER raw_note_objects_no_delete`} {
		if _, err := w.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.db.Exec(`DELETE FROM raw_note_objects WHERE event_id=?`, lastEventID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(`DELETE FROM work_events WHERE event_id=?`, lastEventID); err != nil {
		t.Fatal(err)
	}
	if err := w.VerifyChain(ctx); err == nil {
		t.Fatal("tail deletion was not detected when anchor was not forged")
	}
}

// #85 修正形: valid_from を書いて読む黒箱テスト。kernel 内部ではなく MCP の
// work_post → work_read_note / work_get_digest 経路だけで roundtrip を確かめる。
func TestP5Fix2ValidFromWriteReadBlackBox(t *testing.T) {
	w, clock, _ := setup(t)
	ts := newWorklogMCPHTTP(t, w, staticTestAuth())
	agent := connectMCP(t, ts.URL, "token-a")
	session := startWorkSession(t, agent, "agent")
	validFrom := clock.Now().Unix() - 3600
	post := callTool(t, agent, "work_post", map[string]any{
		"project": "love-machine", "session_id": session, "kind": "note", "body": "valid_from blackbox",
		"valid_from": validFrom,
	})
	if post.IsError {
		t.Fatalf("post: %q", resultText(post))
	}
	noteID := asString(t, structured(t, post)["event_id"])

	read := callTool(t, agent, "work_read_note", map[string]any{"event_id": noteID})
	if read.IsError {
		t.Fatalf("read_note: %q", resultText(read))
	}
	got, ok := structured(t, read)["valid_from"]
	if !ok {
		t.Fatalf("read_note must expose valid_from: %q", resultText(read))
	}
	if int64(got.(float64)) != validFrom {
		t.Fatalf("read_note valid_from = %v, want %d", got, validFrom)
	}

	digest := callTool(t, agent, "work_get_digest", map[string]any{"project": "love-machine"})
	if digest.IsError {
		t.Fatalf("digest: %q", resultText(digest))
	}
	if !strings.Contains(resultText(digest), fmt.Sprintf("valid_from=%d", validFrom)) {
		t.Fatalf("digest must expose valid_from=%d: %q", validFrom, resultText(digest))
	}
}
