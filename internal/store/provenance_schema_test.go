package store

import "testing"

func TestProvenanceSchemaAppendOnlyAndScannerVersion(t *testing.T) {
	db, _ := openTemp(t)
	defer db.Close()
	if !columnExists(t, db, "raw_note_objects", "scanner_version") {
		t.Fatal("raw_note_objects.scanner_version missing")
	}
	if !columnExists(t, db, "work_events", "canonical_version") {
		t.Fatal("work_events.canonical_version missing")
	}
	if _, err := db.Exec(`INSERT INTO work_acks (target_event_id,status,identity,ts) VALUES ('x','seen','i',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE work_acks SET status='done'`); err == nil {
		t.Fatal("work_acks UPDATE must fail")
	}
	if _, err := db.Exec(`DELETE FROM work_acks`); err == nil {
		t.Fatal("work_acks DELETE must fail")
	}
}
