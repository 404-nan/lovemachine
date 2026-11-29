// Package store は love の全永続化の土台となる SQLite 層。
// WAL + synchronous=FULL + foreign keys ON で開き、versioned migration を適用する。
package store

import (
	"database/sql"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// migration は1件のバージョン付きスキーマ変更。
type migration struct {
	version int
	name    string
	sql     string
}

// migrations は適用順。追加は末尾にのみ行う。
var migrations = []migration{
	{1, "001_init", migration001},
	{2, "002_bitemporal_trust", migration002},
	{3, "003_provenance_append_only", migration003},
}

// Open は path の SQLite を開き、未適用 migration を順に実行する。
// 2回目以降の open では全て適用済みなので冪等。
func Open(path string) (*sql.DB, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// in-memory 利用時に複数コネクションで別DBになるのを防ぐ。
	// ファイル利用でも migrate 直後の一貫性のため 1 に固定する。
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS _love_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create _love_migrations: %w", err)
	}

	for _, m := range migrations {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM _love_migrations WHERE version = ?`, m.version).Scan(&n); err != nil {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}
		if n > 0 {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.Exec(`INSERT INTO _love_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
			m.version, m.name, time.Now().UnixMilli()); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}

// migration001 は v3 設計 §8 と messy-note-ingestion-model §7 に基づく初期スキーマ。
// work_events は §7 の worklog_events を v3 の表名に合わせて改名したもの。
const migration001 = `
CREATE TABLE service_tokens (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	role TEXT NOT NULL,
	scopes_json TEXT NOT NULL CHECK (json_valid(scopes_json)),
	expires_at INTEGER NOT NULL,
	revoked_at INTEGER,
	canary INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);

CREATE TABLE audit_events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	event_id TEXT NOT NULL UNIQUE,
	ts INTEGER NOT NULL,
	actor_hash TEXT,
	client_ua TEXT,
	request_id TEXT,
	upstream TEXT,
	tool TEXT,
	status TEXT,
	latency_ms INTEGER,
	request_bytes INTEGER,
	response_bytes INTEGER,
	error_class TEXT,
	prev_hash TEXT NOT NULL UNIQUE,
	hash TEXT NOT NULL UNIQUE
);

CREATE TRIGGER audit_events_no_update BEFORE UPDATE ON audit_events
BEGIN SELECT RAISE(ABORT, 'audit_events is append-only'); END;

CREATE TRIGGER audit_events_no_delete BEFORE DELETE ON audit_events
BEGIN SELECT RAISE(ABORT, 'audit_events is append-only'); END;

CREATE TABLE work_sessions (
	session_id TEXT PRIMARY KEY,
	label TEXT,
	goal TEXT,
	identity TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	ended_at INTEGER
);

CREATE TABLE work_events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	event_id TEXT NOT NULL UNIQUE,
	ts INTEGER NOT NULL,
	project TEXT NOT NULL,
	identity TEXT NOT NULL,
	session_id TEXT NOT NULL,
	actor_advisory TEXT,
	type TEXT NOT NULL,
	kind TEXT NOT NULL CHECK (kind IN (
		'note','inbox','observation','progress','blocker','handoff','supersede','redact'
	)),
	payload_json TEXT NOT NULL CHECK (json_valid(payload_json)),
	refs_json TEXT NOT NULL CHECK (json_valid(refs_json)),
	derived_from_json TEXT NOT NULL CHECK (json_valid(derived_from_json)),
	supersedes TEXT REFERENCES work_events(event_id),
	redacts TEXT REFERENCES work_events(event_id),
	prev_hash TEXT NOT NULL UNIQUE,
	hash TEXT NOT NULL UNIQUE
);

CREATE TRIGGER work_events_no_update BEFORE UPDATE ON work_events
BEGIN SELECT RAISE(ABORT, 'work_events is append-only'); END;

CREATE TRIGGER work_events_no_delete BEFORE DELETE ON work_events
BEGIN SELECT RAISE(ABORT, 'work_events is append-only'); END;

CREATE TABLE raw_note_objects (
	object_hash TEXT PRIMARY KEY,
	event_id TEXT NOT NULL UNIQUE REFERENCES work_events(event_id),
	project TEXT NOT NULL,
	body TEXT NOT NULL,
	body_bytes INTEGER NOT NULL,
	body_sha256 TEXT NOT NULL,
	normalized_hash TEXT NOT NULL,
	simhash64 INTEGER NOT NULL,
	scan_status TEXT NOT NULL CHECK (scan_status IN ('clean','redacted','quarantined')),
	injection_score REAL NOT NULL,
	pii_score REAL NOT NULL,
	redaction_version INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);

CREATE INDEX raw_note_objects_project_time ON raw_note_objects(project, created_at);
CREATE INDEX raw_note_objects_normalized ON raw_note_objects(project, normalized_hash);

CREATE TABLE note_scan_findings (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	object_hash TEXT NOT NULL REFERENCES raw_note_objects(object_hash),
	finding_type TEXT NOT NULL,
	severity TEXT NOT NULL,
	start_offset INTEGER,
	end_offset INTEGER,
	detector TEXT NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE note_structure_links (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	note_event_id TEXT NOT NULL REFERENCES work_events(event_id),
	structured_event_id TEXT NOT NULL REFERENCES work_events(event_id),
	relation TEXT NOT NULL CHECK (relation IN ('primary','supporting','duplicate','contradicting','unclear')),
	confidence TEXT NOT NULL CHECK (confidence IN ('low','medium','high')),
	created_by_event_id TEXT NOT NULL REFERENCES work_events(event_id),
	UNIQUE(note_event_id, structured_event_id, relation)
);

CREATE TABLE work_acks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	target_event_id TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('seen','done','dismissed','snoozed')),
	identity TEXT NOT NULL,
	ts INTEGER NOT NULL,
	note TEXT
);
`

// migration002 は bi-temporal (valid_from/valid_to) と trust tier/taint を
// work_events に追加する。append-only なので書込時に捕捉しない情報は後付けできず、
// 列は全て nullable か default 付きで追加する（既存行は untrusted/untainted 扱い）。
// valid_from/valid_to は unix 秒。NULL は「不明 = learned time と同じ」。
// worklog_quarantined_identities は kernel 側の CREATE IF NOT EXISTS からここへ移管。
// audit_events は監査ログで事実の有効期間を持たないため対象外。
const migration002 = `
ALTER TABLE work_events ADD COLUMN valid_from INTEGER;
ALTER TABLE work_events ADD COLUMN valid_to INTEGER;
ALTER TABLE work_events ADD COLUMN trust_tier TEXT NOT NULL DEFAULT 'untrusted'
	CHECK (trust_tier IN ('owner','system','trusted','untrusted','tainted'));
ALTER TABLE work_events ADD COLUMN tainted INTEGER NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS worklog_quarantined_identities (
	identity TEXT PRIMARY KEY,
	reason TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
`

// migration003 は merge-readiness #10: provenance hash version、raw artifact scan version、
// chain anchor、補助表のappend-only化を追加する。work_eventsの既存行は v1 canonical。
const migration003 = `
ALTER TABLE work_events ADD COLUMN canonical_version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE raw_note_objects ADD COLUMN scanner_version TEXT NOT NULL DEFAULT 'scan-v1';

CREATE TABLE worklog_chain_anchor (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	event_seq INTEGER NOT NULL UNIQUE,
	chain_count INTEGER NOT NULL,
	head_hash TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TRIGGER worklog_chain_anchor_no_update BEFORE UPDATE ON worklog_chain_anchor
BEGIN SELECT RAISE(ABORT, 'worklog_chain_anchor is append-only'); END;
CREATE TRIGGER worklog_chain_anchor_no_delete BEFORE DELETE ON worklog_chain_anchor
BEGIN SELECT RAISE(ABORT, 'worklog_chain_anchor is append-only'); END;

CREATE TRIGGER raw_note_objects_no_update BEFORE UPDATE ON raw_note_objects
BEGIN SELECT RAISE(ABORT, 'raw_note_objects is append-only'); END;
CREATE TRIGGER raw_note_objects_no_delete BEFORE DELETE ON raw_note_objects
BEGIN SELECT RAISE(ABORT, 'raw_note_objects is append-only'); END;
CREATE TRIGGER note_scan_findings_no_update BEFORE UPDATE ON note_scan_findings
BEGIN SELECT RAISE(ABORT, 'note_scan_findings is append-only'); END;
CREATE TRIGGER note_scan_findings_no_delete BEFORE DELETE ON note_scan_findings
BEGIN SELECT RAISE(ABORT, 'note_scan_findings is append-only'); END;
CREATE TRIGGER note_structure_links_no_update BEFORE UPDATE ON note_structure_links
BEGIN SELECT RAISE(ABORT, 'note_structure_links is append-only'); END;
CREATE TRIGGER note_structure_links_no_delete BEFORE DELETE ON note_structure_links
BEGIN SELECT RAISE(ABORT, 'note_structure_links is append-only'); END;
CREATE TRIGGER work_acks_no_update BEFORE UPDATE ON work_acks
BEGIN SELECT RAISE(ABORT, 'work_acks is append-only'); END;
CREATE TRIGGER work_acks_no_delete BEFORE DELETE ON work_acks
BEGIN SELECT RAISE(ABORT, 'work_acks is append-only'); END;
`
