package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func openTemp(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "love.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return db, path
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		t.Fatalf("tableExists: %v", err)
	}
	return n == 1
}

func TestMigrationsApplyInOrderAndIdempotent(t *testing.T) {
	db, path := openTemp(t)

	for _, tbl := range []string{
		"_love_migrations", "service_tokens", "audit_events", "work_sessions",
		"work_events", "raw_note_objects", "note_scan_findings", "note_structure_links", "work_acks",
	} {
		if !tableExists(t, db, tbl) {
			t.Errorf("table %s missing", tbl)
		}
	}

	// migration はバージョン順に記録されている
	rows, err := db.Query(`SELECT version FROM _love_migrations ORDER BY rowid`)
	if err != nil {
		t.Fatalf("query migrations: %v", err)
	}
	defer rows.Close()
	var versions []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, v)
	}
	if len(versions) == 0 {
		t.Fatal("no migrations recorded")
	}
	for i := 1; i < len(versions); i++ {
		if versions[i] <= versions[i-1] {
			t.Errorf("migrations out of order: %v", versions)
		}
	}

	// PRAGMA 確認: WAL / synchronous=FULL(2) / foreign_keys(1)
	var journal string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journal, "wal") {
		t.Errorf("journal_mode = %s, want wal", journal)
	}
	var sync int
	if err := db.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != 2 {
		t.Errorf("synchronous = %d, want 2 (FULL)", sync)
	}
	var fk int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}

	// 一度閉じて開き直しても冪等（migration 重複適用なし）
	countBefore := len(versions)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	var countAfter int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM _love_migrations`).Scan(&countAfter); err != nil {
		t.Fatal(err)
	}
	if countAfter != countBefore {
		t.Errorf("migration count changed after reopen: %d -> %d", countBefore, countAfter)
	}
}

func insertWorkEvent(t *testing.T, db *sql.DB, eventID string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO work_events
		(event_id, ts, project, identity, session_id, type, kind, payload_json, refs_json, derived_from_json, prev_hash, hash)
		VALUES (?, 0, 'p', 'i', 's', 'note.captured', 'note', '{}', '[]', '[]', ?, ?)`,
		eventID, GenesisPrevHash, eventID)
	if err != nil {
		t.Fatalf("insert work_events: %v", err)
	}
}

func insertAuditEvent(t *testing.T, db *sql.DB, eventID string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO audit_events (event_id, ts, prev_hash, hash) VALUES (?, 0, ?, ?)`,
		eventID, GenesisPrevHash, eventID)
	if err != nil {
		t.Fatalf("insert audit_events: %v", err)
	}
}

func TestWorkEventsAppendOnly(t *testing.T) {
	db, _ := openTemp(t)
	defer db.Close()
	insertWorkEvent(t, db, "we1")

	if _, err := db.Exec(`UPDATE work_events SET ts = 1 WHERE event_id = 'we1'`); err == nil {
		t.Error("UPDATE on work_events must fail")
	}
	if _, err := db.Exec(`DELETE FROM work_events WHERE event_id = 'we1'`); err == nil {
		t.Error("DELETE on work_events must fail")
	}
	// 失敗後も元レコードが残っている
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM work_events WHERE event_id = 'we1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("work_events row lost or duplicated: count=%d", n)
	}
}

func TestAuditEventsAppendOnly(t *testing.T) {
	db, _ := openTemp(t)
	defer db.Close()
	insertAuditEvent(t, db, "ae1")

	if _, err := db.Exec(`UPDATE audit_events SET ts = 1 WHERE event_id = 'ae1'`); err == nil {
		t.Error("UPDATE on audit_events must fail")
	}
	if _, err := db.Exec(`DELETE FROM audit_events WHERE event_id = 'ae1'`); err == nil {
		t.Error("DELETE on audit_events must fail")
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	db, _ := openTemp(t)
	defer db.Close()
	// 存在しない event を参照する raw_note_objects は FK 違反で失敗する
	_, err := db.Exec(`INSERT INTO raw_note_objects
		(object_hash, event_id, project, body, body_bytes, body_sha256, normalized_hash, simhash64, scan_status, injection_score, pii_score, created_at)
		VALUES ('oh', 'no-such-event', 'p', 'b', 1, 'x', 'y', 0, 'clean', 0, 0, 0)`)
	if err == nil {
		t.Error("foreign key violation must fail")
	}
}
