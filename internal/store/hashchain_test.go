package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
)

// testEvent は hash chain 検証用の最小レコード。canonical serialization は
// この struct を encoding/json で marshal したもの（フィールド宣言順で固定）。
type testEvent struct {
	EventID string `json:"event_id"`
	Seq     int64  `json:"seq"`
	Body    string `json:"body"`
}

func canonical(t *testing.T, e testEvent) []byte {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// appendN は genesis から n 件の chain を構築する。
func appendN(t *testing.T, n int) []ChainRecord {
	t.Helper()
	prev := GenesisPrevHash
	var recs []ChainRecord
	for i := 0; i < n; i++ {
		e := testEvent{EventID: fmt.Sprintf("ev%d", i), Seq: int64(i + 1), Body: fmt.Sprintf("body-%d", i)}
		c := canonical(t, e)
		h := ChainHash(prev, c)
		recs = append(recs, ChainRecord{Seq: e.Seq, PrevHash: prev, Hash: h, Canonical: c})
		prev = h
	}
	return recs
}

func TestVerifyChainClean(t *testing.T) {
	recs := appendN(t, 3)
	if err := VerifyChain(recs); err != nil {
		t.Errorf("clean chain must verify: %v", err)
	}
}

func TestVerifyChainDetectsTamper(t *testing.T) {
	recs := appendN(t, 3)
	// 1件目の本文を改ざん（canonical だけ差し替え）
	e := testEvent{EventID: "ev0", Seq: 1, Body: "forged"}
	recs[0].Canonical = canonical(t, e)
	if err := VerifyChain(recs); err == nil {
		t.Error("tampered record must fail verification")
	}
}

func TestVerifyChainDetectsMiddleDeletion(t *testing.T) {
	recs := appendN(t, 4)
	// 中間レコード(seq=2)を削除
	deleted := append(recs[:1:1], recs[2:]...)
	if err := VerifyChain(deleted); err == nil {
		t.Error("chain with deleted middle record must fail verification")
	}
}

func TestVerifyChainDetectsWrongOrder(t *testing.T) {
	recs := appendN(t, 3)
	recs[1], recs[2] = recs[2], recs[1]
	if err := VerifyChain(recs); err == nil {
		t.Error("wrongly ordered chain must fail verification")
	}
}

// insertChainedWorkEvent は hash chain を正しく繋いだ work_events 行を DB に書く。
// テスト用に canonical は payload_json 相当部分のみで構成する。
func insertChainedWorkEvent(t *testing.T, db *sql.DB, seq int, body, prevHash string) string {
	t.Helper()
	e := testEvent{EventID: fmt.Sprintf("wev%d", seq), Seq: int64(seq), Body: body}
	c := canonical(t, e)
	h := ChainHash(prevHash, c)
	payload, _ := json.Marshal(map[string]string{"body": body})
	_, err := db.Exec(`INSERT INTO work_events
		(event_id, ts, project, identity, session_id, type, kind, payload_json, refs_json, derived_from_json, prev_hash, hash)
		VALUES (?, ?, 'p', 'i', 's', 'note.captured', 'note', ?, '[]', '[]', ?, ?)`,
		e.EventID, seq, payload, prevHash, h)
	if err != nil {
		t.Fatalf("insert chained work_events: %v", err)
	}
	return h
}

func loadChain(t *testing.T, db *sql.DB) []ChainRecord {
	t.Helper()
	rows, err := db.Query(`SELECT seq, event_id, payload_json, prev_hash, hash FROM work_events ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var recs []ChainRecord
	for rows.Next() {
		var seq int64
		var eventID, payloadJSON, prevHash, hash string
		if err := rows.Scan(&seq, &eventID, &payloadJSON, &prevHash, &hash); err != nil {
			t.Fatal(err)
		}
		// DB の payload_json から body を復元して canonical を再構築する
		var p struct {
			Body string `json:"body"`
		}
		if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
			t.Fatal(err)
		}
		c := canonical(t, testEvent{EventID: eventID, Seq: seq, Body: p.Body})
		recs = append(recs, ChainRecord{Seq: seq, PrevHash: prevHash, Hash: hash, Canonical: c})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return recs
}

func TestChainSurvivesCloseReopen(t *testing.T) {
	db, path := openTemp(t)
	prev := GenesisPrevHash
	for i := 1; i <= 3; i++ {
		prev = insertChainedWorkEvent(t, db, i, fmt.Sprintf("body-%d", i), prev)
	}
	if err := VerifyChain(loadChain(t, db)); err != nil {
		t.Fatalf("chain before close must verify: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if err := VerifyChain(loadChain(t, db2)); err != nil {
		t.Errorf("chain after reopen must verify: %v", err)
	}
}
