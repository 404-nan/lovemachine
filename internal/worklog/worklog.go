// Package worklog は love gateway の append-only operational event log kernel。
// canonical memory ではなく、複数チャット協調のための半信頼イベントログ。
// MCP/HTTP 層は後の phase。ここでは *sql.DB 上の純粋なドメインロジックのみ。
package worklog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/404-nan/lovemachine/internal/store"
)

// Clock は時刻源。lease 期限テストのため差し替え可能にする。
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// FakeClock はテスト用の手動進行時計。
type FakeClock struct {
	T time.Time
}

func (c *FakeClock) Now() time.Time          { return c.T }
func (c *FakeClock) Advance(d time.Duration) { c.T = c.T.Add(d) }

// Scope は書き込み主体の権限。token 認証は後段、ここでは信頼済み入力として受け取る。
type Scope string

const (
	ScopeAgent     Scope = "agent"
	ScopeCommander Scope = "commander"
	ScopeAdmin     Scope = "admin"
	ScopeHuman     Scope = "human"
)

func (s Scope) valid() bool {
	switch s {
	case ScopeAgent, ScopeCommander, ScopeAdmin, ScopeHuman:
		return true
	}
	return false
}

// isHumanish は人間または管理者権限か。
func (s Scope) isHumanish() bool { return s == ScopeAdmin || s == ScopeHuman }

const (
	// MaxNoteBodyBytes は §5.2 の raw note 上限 16KB。
	MaxNoteBodyBytes = 16 * 1024
	// MaxPayloadBytes は structured event payload の上限 4KB。
	MaxPayloadBytes = 4 * 1024
	// FileLease は file lock の advisory lease 10分。
	FileLease = 10 * time.Minute
	// excerptMaxRunes は digest/inbox excerpt の最大文字数。
	excerptMaxRunes = 160
)

// Worklog は kernel 本体。db は store.Open 済みのものを使う。
type Worklog struct {
	db    *sql.DB
	clock Clock

	// rate/quarantine hook の閾値。0 以下なら default。
	WritesPerHourLimit     int
	RepeatFingerprintLimit int
	WritesPerDayLimit      int
}

// New は Worklog を作る。
// worklog_quarantined_identities は store migration 002 で作られる
// （スキーマの正本は migration に一本化。kernel 側の CREATE IF NOT EXISTS は撤去した）。
func New(db *sql.DB, clock Clock) (*Worklog, error) {
	if clock == nil {
		clock = realClock{}
	}
	w := &Worklog{
		db:                     db,
		clock:                  clock,
		WritesPerHourLimit:     120,
		RepeatFingerprintLimit: 5,
		WritesPerDayLimit:      2000,
	}
	return w, nil
}

// Event は work_events の1レコード。
type Event struct {
	Seq           int64
	EventID       string
	Ts            time.Time
	Project       string
	Identity      string
	SessionID     string
	ActorAdvisory string
	Type          string
	Kind          string
	Payload       map[string]any
	Refs          []string
	DerivedFrom   []string
	Supersedes    string
	Redacts       string
	PrevHash      string
	Hash          string

	// bi-temporal: ValidFrom は fact が世界で真になった時刻 (nil = 不明、ts と同じとみなす)。
	// ValidTo は書込時点で既に無効化が分かっている場合のみ入る（通常は nil。
	// supersede による事後の無効化は行を変更せず投影層で導出する。resolve.go 参照）。
	ValidFrom *time.Time
	ValidTo   *time.Time
	// TrustTier は server 付与の信頼段位 (owner|system|trusted|untrusted|tainted)。
	// client は決して指定できない。Tainted は内容が外部/ネット/非信頼ソース由来か。
	TrustTier string
	Tainted   bool
}

// canonicalEvent は hash chain の canonical serialization。
// store.ChainHash の定義に合わせ、struct フィールド宣言順で固定し map 順に依存しない。
type canonicalEvent struct {
	EventID       string          `json:"event_id"`
	Ts            int64           `json:"ts"`
	Project       string          `json:"project"`
	Identity      string          `json:"identity"`
	SessionID     string          `json:"session_id"`
	ActorAdvisory string          `json:"actor_advisory"`
	Type          string          `json:"type"`
	Kind          string          `json:"kind"`
	Payload       json.RawMessage `json:"payload"`
	Refs          []string        `json:"refs"`
	DerivedFrom   []string        `json:"derived_from"`
	Supersedes    string          `json:"supersedes"`
	Redacts       string          `json:"redacts"`
}

// canonicalEventV2 は merge-readiness #10 の provenance-aware serialization。
// valid/trust/taint は server確定値であり、改ざん検出のため hash 対象に含める。
type canonicalEventV2 struct {
	SchemaVersion int             `json:"schema_version"`
	EventID       string          `json:"event_id"`
	Ts            int64           `json:"ts"`
	Project       string          `json:"project"`
	Identity      string          `json:"identity"`
	SessionID     string          `json:"session_id"`
	ActorAdvisory string          `json:"actor_advisory"`
	Type          string          `json:"type"`
	Kind          string          `json:"kind"`
	Payload       json.RawMessage `json:"payload"`
	Refs          []string        `json:"refs"`
	DerivedFrom   []string        `json:"derived_from"`
	Supersedes    string          `json:"supersedes"`
	Redacts       string          `json:"redacts"`
	ValidFrom     *int64          `json:"valid_from"`
	ValidTo       *int64          `json:"valid_to"`
	TrustTier     string          `json:"trust_tier"`
	Tainted       bool            `json:"tainted"`
}

// canonicalPayload は payload map を決定的に canonical 化する。
// encoding/json は map キーをソートして出力するので冪等。
func canonicalPayload(p map[string]any) ([]byte, error) {
	if p == nil {
		p = map[string]any{}
	}
	return json.Marshal(p)
}

func marshalStrings(s []string) []byte {
	if s == nil {
		s = []string{}
	}
	b, _ := json.Marshal(s)
	return b
}

// eventInput は append 内部表現。server 付与項目は含まない。
type eventInput struct {
	Project       string
	Identity      string
	SessionID     string
	ActorAdvisory string
	Type          string
	Kind          string
	Payload       map[string]any
	Refs          []string
	DerivedFrom   []string
	Supersedes    string
	Redacts       string

	// ValidFrom は client が advisory に渡せる世界時刻 (unix 秒)。nil 可。
	ValidFrom *int64
	// TrustTier/Tainted は server が確定する値。呼出側 (capture/append) が
	// scope/scan/derived_from から決定して渡す。client 入力は一切信用しない。
	TrustTier string
	Tainted   bool
}

// lastHash は chain の最新 hash を返す。空なら genesis。
func lastHash(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	var h string
	err := q.QueryRowContext(ctx, `SELECT hash FROM work_events ORDER BY seq DESC LIMIT 1`).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return store.GenesisPrevHash, nil
	}
	if err != nil {
		return "", err
	}
	return h, nil
}

// appendEventTx は tx 内で event を hash chain 付きで append する。
// 必ずトランザクション内で呼ぶこと（chain の一貫性は tx 単位で守る）。
func (w *Worklog) appendEventTx(ctx context.Context, tx *sql.Tx, in eventInput) (*Event, error) {
	return w.appendEventTxID(ctx, tx, in, "")
}

// appendEventTxID は event id を外部指定できる版。capture が object_hash を
// payload に含めるには id を先に確定する必要がある場合に使う。
func (w *Worklog) appendEventTxID(ctx context.Context, tx *sql.Tx, in eventInput, forceID string) (*Event, error) {
	id := forceID
	var err error
	if id == "" {
		id, err = store.NewIDAt(w.clock.Now())
		if err != nil {
			return nil, err
		}
	}
	ts := w.clock.Now().UnixMilli()
	// valid_from は client 申告の世界時刻なので異常値だけ clamp する:
	// 1日より先の未来は reject。過去はどんなに古くても fact の性質上あり得るので許す。
	if in.ValidFrom != nil && *in.ValidFrom > w.clock.Now().Add(24*time.Hour).Unix() {
		return nil, verr("valid_from is more than 1 day in the future")
	}
	trustTier := in.TrustTier
	if trustTier == "" {
		// 呼出側が必ず確定させる設計だが、防御的に最低位に倒す。
		trustTier = "untrusted"
	}
	// tainted は信頼区分として最も弱い。trusted/owner+tainted の矛盾行を残さない。
	if in.Tainted {
		trustTier = "tainted"
	}
	payloadJSON, err := canonicalPayload(in.Payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	refsJSON := marshalStrings(in.Refs)
	derivedJSON := marshalStrings(in.DerivedFrom)

	prev, err := lastHash(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read chain head: %w", err)
	}
	if in.Refs == nil {
		in.Refs = []string{}
	}
	if in.DerivedFrom == nil {
		in.DerivedFrom = []string{}
	}
	ce := canonicalEventV2{
		SchemaVersion: 2,
		EventID:       id,
		Ts:            ts,
		Project:       in.Project,
		Identity:      in.Identity,
		SessionID:     in.SessionID,
		ActorAdvisory: in.ActorAdvisory,
		Type:          in.Type,
		Kind:          in.Kind,
		Payload:       payloadJSON,
		Refs:          in.Refs,
		DerivedFrom:   in.DerivedFrom,
		Supersedes:    in.Supersedes,
		Redacts:       in.Redacts,
		ValidFrom:     in.ValidFrom,
		ValidTo:       nil,
		TrustTier:     trustTier,
		Tainted:       in.Tainted,
	}
	canonical, err := json.Marshal(ce)
	if err != nil {
		return nil, err
	}
	hash := store.ChainHash(prev, canonical)

	res, err := tx.ExecContext(ctx, `INSERT INTO work_events
		(event_id, ts, project, identity, session_id, actor_advisory, type, kind,
		 payload_json, refs_json, derived_from_json, supersedes, redacts, prev_hash, hash,
		 valid_from, trust_tier, tainted, canonical_version)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, ts, in.Project, in.Identity, in.SessionID, in.ActorAdvisory, in.Type, in.Kind,
		string(payloadJSON), string(refsJSON), string(derivedJSON),
		nullstr(in.Supersedes), nullstr(in.Redacts), prev, hash,
		nullint(in.ValidFrom), trustTier, boolint(in.Tainted), 2)
	if err != nil {
		return nil, fmt.Errorf("insert work_event: %w", err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	var chainCount int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_events`).Scan(&chainCount); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO worklog_chain_anchor (event_seq, chain_count, head_hash, created_at) VALUES (?,?,?,?)`,
		seq, chainCount, hash, ts); err != nil {
		return nil, fmt.Errorf("insert chain anchor: %w", err)
	}
	var validFrom *time.Time
	if in.ValidFrom != nil {
		t := time.Unix(*in.ValidFrom, 0)
		validFrom = &t
	}
	ev := &Event{
		ValidFrom:     validFrom,
		TrustTier:     trustTier,
		Tainted:       in.Tainted,
		Seq:           seq,
		EventID:       id,
		Ts:            time.UnixMilli(ts),
		Project:       in.Project,
		Identity:      in.Identity,
		SessionID:     in.SessionID,
		ActorAdvisory: in.ActorAdvisory,
		Type:          in.Type,
		Kind:          in.Kind,
		Payload:       in.Payload,
		Refs:          in.Refs,
		DerivedFrom:   in.DerivedFrom,
		Supersedes:    in.Supersedes,
		Redacts:       in.Redacts,
		PrevHash:      prev,
		Hash:          hash,
	}
	return ev, nil
}

func nullstr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullint(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func boolint(b bool) int {
	if b {
		return 1
	}
	return 0
}

// scanEventColumns は work_events 読み出し共通の SELECT 列。
// valid_from/valid_to は unix 秒の nullable INTEGER。
const scanEventColumns = `seq, event_id, ts, project, identity, session_id, COALESCE(actor_advisory,''), type, kind,
	payload_json, refs_json, derived_from_json, COALESCE(supersedes,''), COALESCE(redacts,''), prev_hash, hash,
	valid_from, valid_to, trust_tier, tainted`

// scanBitemporal は valid_from/valid_to/trust/taint の scan 共通処理。
func scanBitemporal(ev *Event, validFrom, validTo sql.NullInt64, tier string, tainted int) {
	if validFrom.Valid {
		t := time.Unix(validFrom.Int64, 0)
		ev.ValidFrom = &t
	}
	if validTo.Valid {
		t := time.Unix(validTo.Int64, 0)
		ev.ValidTo = &t
	}
	ev.TrustTier = tier
	ev.Tainted = tainted != 0
}

// loadEvents は project 問わず全 event を seq 昇順で読む。
func (w *Worklog) loadEvents(ctx context.Context, project string) ([]*Event, error) {
	q := `SELECT ` + scanEventColumns + ` FROM work_events`
	args := []any{}
	if project != "" {
		q += ` WHERE project = ?`
		args = append(args, project)
	}
	q += ` ORDER BY seq ASC`
	rows, err := w.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		var ev Event
		var ts int64
		var payloadJSON, refsJSON, derivedJSON string
		var validFrom, validTo sql.NullInt64
		var tainted int
		if err := rows.Scan(&ev.Seq, &ev.EventID, &ts, &ev.Project, &ev.Identity, &ev.SessionID,
			&ev.ActorAdvisory, &ev.Type, &ev.Kind, &payloadJSON, &refsJSON, &derivedJSON,
			&ev.Supersedes, &ev.Redacts, &ev.PrevHash, &ev.Hash,
			&validFrom, &validTo, &ev.TrustTier, &tainted); err != nil {
			return nil, err
		}
		ev.Ts = time.UnixMilli(ts)
		scanBitemporal(&ev, validFrom, validTo, ev.TrustTier, tainted)
		if err := json.Unmarshal([]byte(payloadJSON), &ev.Payload); err != nil {
			return nil, fmt.Errorf("corrupt payload in event %s: %w", ev.EventID, err)
		}
		if err := json.Unmarshal([]byte(refsJSON), &ev.Refs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(derivedJSON), &ev.DerivedFrom); err != nil {
			return nil, err
		}
		out = append(out, &ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	applyEffectiveValidTo(out)
	return out, nil
}

// VerifyChain は work_events の hash chain 全体を検証する。
// v1/v2 canonical を行ごとに使い分け、chain anchor・raw artifact digestも照合する。
func (w *Worklog) VerifyChain(ctx context.Context) error {
	rows, err := w.db.QueryContext(ctx, `SELECT seq, event_id, ts, project, identity, session_id,
		COALESCE(actor_advisory,''), type, kind, payload_json, refs_json, derived_from_json,
		COALESCE(supersedes,''), COALESCE(redacts,''), prev_hash, hash,
		valid_from, valid_to, trust_tier, tainted, canonical_version
		FROM work_events ORDER BY seq ASC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type artifactCheck struct {
		seq                      int64
		eventID, digest, objHash string
	}
	var recs []store.ChainRecord
	var artifacts []artifactCheck
	var lastSeq int64
	var lastHash string
	var count int64
	for rows.Next() {
		var r store.ChainRecord
		var ce canonicalEvent
		var payload, refs, derived string
		var validFrom, validTo sql.NullInt64
		var tier string
		var tainted, version int
		if err := rows.Scan(&r.Seq, &ce.EventID, &ce.Ts, &ce.Project, &ce.Identity, &ce.SessionID,
			&ce.ActorAdvisory, &ce.Type, &ce.Kind, &payload, &refs, &derived,
			&ce.Supersedes, &ce.Redacts, &r.PrevHash, &r.Hash,
			&validFrom, &validTo, &tier, &tainted, &version); err != nil {
			return err
		}
		var refList, derivedList []string
		if err := json.Unmarshal([]byte(refs), &refList); err != nil {
			return fmt.Errorf("chain seq %d: bad refs json: %w", r.Seq, err)
		}
		if err := json.Unmarshal([]byte(derived), &derivedList); err != nil {
			return fmt.Errorf("chain seq %d: bad derived json: %w", r.Seq, err)
		}
		if refList == nil {
			refList = []string{}
		}
		if derivedList == nil {
			derivedList = []string{}
		}
		if version != 1 && version != 2 {
			return fmt.Errorf("chain seq %d: unsupported canonical_version %d", r.Seq, version)
		}
		var canonical []byte
		if version == 2 {
			var vf, vt *int64
			if validFrom.Valid {
				vf = &validFrom.Int64
			}
			if validTo.Valid {
				vt = &validTo.Int64
			}
			canonical, err = json.Marshal(canonicalEventV2{
				SchemaVersion: 2, EventID: ce.EventID, Ts: ce.Ts, Project: ce.Project,
				Identity: ce.Identity, SessionID: ce.SessionID, ActorAdvisory: ce.ActorAdvisory,
				Type: ce.Type, Kind: ce.Kind, Payload: json.RawMessage(payload), Refs: refList,
				DerivedFrom: derivedList, Supersedes: ce.Supersedes, Redacts: ce.Redacts,
				ValidFrom: vf, ValidTo: vt, TrustTier: tier, Tainted: tainted != 0,
			})
		} else {
			ce.Payload, ce.Refs, ce.DerivedFrom = json.RawMessage(payload), refList, derivedList
			canonical, err = json.Marshal(ce)
		}
		if err != nil {
			return err
		}
		r.Canonical = canonical
		recs = append(recs, r)
		lastSeq, lastHash, count = r.Seq, r.Hash, count+1
		if version == 2 && (ce.Type == "note.captured" || ce.Type == "inbox.captured") {
			var payloadMap map[string]any
			if err := json.Unmarshal([]byte(payload), &payloadMap); err != nil {
				return fmt.Errorf("chain seq %d: bad capture payload json: %w", r.Seq, err)
			}
			digest, _ := payloadMap["body_sha256"].(string)
			if digest == "" {
				return fmt.Errorf("chain seq %d: v2 capture missing body_sha256", r.Seq)
			}
			objHash, _ := payloadMap["object_hash"].(string)
			if objHash == "" {
				return fmt.Errorf("chain seq %d: v2 capture missing object_hash", r.Seq)
			}
			artifacts = append(artifacts, artifactCheck{r.Seq, ce.EventID, digest, objHash})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(recs) == 0 {
		return fmt.Errorf("worklog chain is empty or fully deleted")
	}
	if err := store.VerifyChain(recs); err != nil {
		return err
	}

	// DB内 anchor と最新 head/count を照合する。event表だけの中間挿入・tail削除はここで失敗する。
	var anchorSeq, anchorCount int64
	var anchorHash string
	err = w.db.QueryRowContext(ctx, `SELECT event_seq, chain_count, head_hash FROM worklog_chain_anchor ORDER BY event_seq DESC LIMIT 1`).Scan(&anchorSeq, &anchorCount, &anchorHash)
	if err != nil {
		return fmt.Errorf("chain anchor missing: %w", err)
	}
	if anchorSeq != lastSeq || anchorCount != count || anchorHash != lastHash {
		return fmt.Errorf("chain anchor mismatch: anchor(seq=%d count=%d hash=%s) actual(seq=%d count=%d hash=%s)", anchorSeq, anchorCount, anchorHash, lastSeq, count, lastHash)
	}
	var badAnchor int
	if err := w.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (
		SELECT a1.event_seq FROM worklog_chain_anchor a1
		LEFT JOIN worklog_chain_anchor a2 ON a2.id = a1.id - 1
		WHERE a2.id IS NOT NULL AND (a1.event_seq <= a2.event_seq OR a1.chain_count <= a2.chain_count)
	)`).Scan(&badAnchor); err != nil {
		return err
	}
	if badAnchor != 0 {
		return fmt.Errorf("chain anchor sequence/count is not monotonic")
	}

	// raw artifact digest はcapture eventのhash対象なので、本文改ざんを第二防御として検出する。
	for _, a := range artifacts {
		var objectHash, body, columnDigest string
		err := w.db.QueryRowContext(ctx, `SELECT object_hash, body, body_sha256 FROM raw_note_objects WHERE event_id = ?`, a.eventID).Scan(&objectHash, &body, &columnDigest)
		if err != nil {
			return fmt.Errorf("raw artifact missing for %s: %w", a.eventID, err)
		}
		if objectHash != a.objHash {
			return fmt.Errorf("raw artifact object_hash mismatch at seq %d", a.seq)
		}
		actual := sha256hex(body)
		if actual != a.digest || columnDigest != a.digest {
			return fmt.Errorf("raw artifact digest mismatch at seq %d", a.seq)
		}
	}
	return nil
}
