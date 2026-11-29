package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func columnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var defaultValue any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			t.Fatal(err)
		}
		if name == column {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return false
}

// migration 002 は新規 DB へ適用され、close/reopen しても重複適用されない。
func TestMigration002ColumnsAndReopenIdempotent(t *testing.T) {
	db, path := openTemp(t)

	for _, col := range []string{"valid_from", "valid_to", "trust_tier", "tainted"} {
		if !columnExists(t, db, "work_events", col) {
			t.Fatalf("work_events.%s missing", col)
		}
	}
	if !tableExists(t, db, "worklog_quarantined_identities") {
		t.Fatal("worklog_quarantined_identities missing")
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen must be idempotent: %v", err)
	}
	defer db2.Close()
	var n int
	if err := db2.QueryRow(`SELECT COUNT(*) FROM _love_migrations WHERE version = 2`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("migration 002 recorded %d times, want 1", n)
	}
}

// 既に migration 001 だけの DB に行があり、さらに旧 kernel が作った
// quarantine 補助表が残っていても、002 の ALTER が途中失敗せず適用される。
func TestMigration002AppliesToExistingPopulatedDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")

	saved := append([]migration(nil), migrations...)
	defer func() { migrations = saved }()
	migrations = migrations[:1]

	db, err := Open(path)
	if err != nil {
		t.Fatalf("open legacy schema: %v", err)
	}
	insertWorkEvent(t, db, "legacy-event")
	// 旧 Worklog.New はこの表を migration 外で CREATE IF NOT EXISTS していた。
	// 既存 DB を壊さないことが migration 移管の前提なので、同じ状態を再現する。
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS worklog_quarantined_identities (
		identity TEXT PRIMARY KEY,
		reason TEXT NOT NULL,
		created_at INTEGER NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	migrations = saved
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("migration 002 must apply to populated legacy DB: %v", err)
	}
	defer db2.Close()

	var validFrom, validTo sql.NullInt64
	var tier string
	var tainted int
	if err := db2.QueryRow(`SELECT valid_from, valid_to, trust_tier, tainted
		FROM work_events WHERE event_id = 'legacy-event'`).Scan(&validFrom, &validTo, &tier, &tainted); err != nil {
		t.Fatalf("read migrated legacy row: %v", err)
	}
	if validFrom.Valid || validTo.Valid {
		t.Fatalf("legacy temporal columns must be NULL: from=%v to=%v", validFrom, validTo)
	}
	if tier != "untrusted" || tainted != 0 {
		t.Fatalf("legacy trust defaults wrong: tier=%q tainted=%d", tier, tainted)
	}
	if !tableExists(t, db2, "worklog_quarantined_identities") {
		t.Fatal("quarantine table missing after migration")
	}
}
