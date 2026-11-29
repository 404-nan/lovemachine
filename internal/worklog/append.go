package worklog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// AppendInput は work_append_event 相当の入力。
// Identity/SessionID/Scope は server 側で確定済みの信頼入力として受け取る。
type AppendInput struct {
	Project   string
	Identity  string
	SessionID string
	Scope     Scope
	Client    *ClientEvent // strict decode 済み client 入力
}

// AppendEvent は structured event を検証して append する。
// client の server-assigned 項目は DecodeClientEvent 時点で無効化済み（ここでは使わない）。
func (w *Worklog) AppendEvent(ctx context.Context, in AppendInput) (*Event, error) {
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		ev, err := w.appendEventOnce(ctx, in)
		if err == nil {
			return ev, nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "busy") && !strings.Contains(strings.ToLower(err.Error()), "locked") {
			return nil, err
		}
		lastErr = err
		time.Sleep(time.Duration(10+attempt*10) * time.Millisecond)
	}
	return nil, lastErr
}

func (w *Worklog) appendEventOnce(ctx context.Context, in AppendInput) (*Event, error) {
	if in.Client == nil {
		return nil, verr("client event is required")
	}
	if err := validateProjectName(in.Project); err != nil {
		return nil, err
	}
	c := in.Client
	kind, err := validateTypeKind(c.Type, c.Kind)
	if err != nil {
		return nil, err
	}
	if err := validateScope(in.Scope, kind); err != nil {
		return nil, err
	}
	// capture 系 type は CaptureNote 経路専用。直接 append させない。
	if c.Type == "note.captured" || c.Type == "inbox.captured" {
		return nil, verr("type %q must go through CaptureNote", c.Type)
	}
	if err := validateStructuredPayload(c.Type, c.Payload); err != nil {
		return nil, err
	}
	if err := sanitizeClientEvent(c); err != nil {
		return nil, err
	}
	if err := w.requireSession(ctx, in.SessionID, in.Identity); err != nil {
		return nil, err
	}
	if err := w.checkWriteAllowed(ctx, in.Identity); err != nil {
		return nil, err
	}

	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	ev, err := w.appendValidatedTx(ctx, tx, in, c, kind)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit append: %w", err)
	}
	return ev, nil
}

// appendValidatedTx は type 別の意味論検査を行ってから append する。
// structure_notes からも再利用する。
func (w *Worklog) appendValidatedTx(ctx context.Context, tx *sql.Tx, in AppendInput, c *ClientEvent, kind string) (*Event, error) {
	if c.ValidTo != nil {
		return nil, verr("top-level valid_to is server/projection-derived and must not be supplied")
	}
	supersedes := ""
	redacts := ""

	switch c.Type {
	case "event.superseded":
		target := payloadStr(c.Payload, "target_event_id")
		if target == "" {
			return nil, verr("event.superseded requires payload.target_event_id")
		}
		if err := w.checkSupersedable(ctx, tx, target, in); err != nil {
			return nil, err
		}
		supersedes = target

	case "event.redacted":
		target := payloadStr(c.Payload, "target_event_id")
		if target == "" {
			return nil, verr("event.redacted requires payload.target_event_id")
		}
		// tx 内では必ず tx を使う（MaxOpenConns=1 で db 直接はデッドロックする）
		var targetProject string
		if err := tx.QueryRowContext(ctx,
			`SELECT project FROM work_events WHERE event_id = ?`, target).Scan(&targetProject); err != nil {
			return nil, verr("redact target not found")
		}
		if targetProject != in.Project {
			return nil, verr("redact target belongs to another project")
		}
		if payloadBool(c.Payload, "whole_body") && !in.Scope.isHumanish() {
			return nil, verr("whole_body redact requires admin/human scope")
		}
		redacts = target

	case "file.released", "file.heartbeat":
		path := payloadStr(c.Payload, "path")
		if path == "" {
			return nil, verr("%s requires payload.path", c.Type)
		}
		force := payloadBool(c.Payload, "force")
		if err := w.checkFileOwnership(ctx, tx, path, in, force); err != nil {
			return nil, err
		}

	case "file.claimed":
		if payloadStr(c.Payload, "path") == "" {
			return nil, verr("file.claimed requires payload.path")
		}
		// advisory lock なので競合していても append は許す。衝突は projection で可視化。

	case "handoff.accepted":
		offer := payloadStr(c.Payload, "offer_event_id")
		if offer == "" {
			return nil, verr("handoff.accepted requires payload.offer_event_id")
		}
		if err := w.checkHandoffAcceptable(ctx, tx, offer, in.Project, payloadStr(c.Payload, "task_id")); err != nil {
			return nil, err
		}
		if payloadStr(c.Payload, "task_id") == "" {
			var payloadJSON string
			if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM work_events WHERE event_id = ?`, offer).Scan(&payloadJSON); err == nil {
				var offerPayload map[string]any
				if json.Unmarshal([]byte(payloadJSON), &offerPayload) == nil {
					c.Payload["task_id"] = payloadStr(offerPayload, "task_id")
				}
			}
		}

	case "handoff.offered":
		// handoff は offer event id 自身が handoff id になる。追加検査なし。

	case "task.reviewed":
		// independent review: reviewer は完了報告者と別identityでなければならない。
		taskID := payloadStr(c.Payload, "task_id")
		var completer string
		err := tx.QueryRowContext(ctx, `SELECT identity FROM work_events WHERE type = 'task.completed' AND project = ? AND json_extract(payload_json,'$.task_id') = ? ORDER BY seq DESC LIMIT 1`, in.Project, taskID).Scan(&completer)
		if err != nil {
			return nil, verr("task.reviewed target completion not found")
		}
		if completer == in.Identity {
			return nil, verr("task.reviewed requires an identity independent from the completion reporter")
		}

	case "task.completed":
		// evidence は validateStructuredPayload で検査済み
	}

	// trust 決定 (server-assigned。client の trust_tier/tainted は Decode 時点で無視済み):
	//   commander scope → trusted (司令塔は人間の代理として整理済み情報を書く)
	//   human/admin scope → owner (owner 本人の発話)
	//   agent scope → untrusted (agent の自己申告)
	//   system tier は system 生成 event 用だが、現状 system が自動発行する event は無い。
	// tainted は derived_from のいずれかが tainted なら伝播する (§taint 一次資料汚染)。
	tainted, err := derivedTaintTx(ctx, tx, c.DerivedFrom)
	if err != nil {
		return nil, err
	}
	ev, err := w.appendEventTx(ctx, tx, eventInput{
		Project:       in.Project,
		Identity:      in.Identity,
		SessionID:     in.SessionID,
		ActorAdvisory: c.ActorAdvisory,
		Type:          c.Type,
		Kind:          kind,
		Payload:       c.Payload,
		Refs:          c.Refs,
		DerivedFrom:   c.DerivedFrom,
		Supersedes:    supersedes,
		Redacts:       redacts,
		ValidFrom:     c.ValidFrom,
		TrustTier:     trustTierForScope(in.Scope),
		Tainted:       tainted,
	})
	if err != nil {
		return nil, err
	}

	// type ごとの副作用
	switch c.Type {
	case "session.ended":
		if err := w.endSessionTx(ctx, tx, in.SessionID); err != nil {
			return nil, err
		}
	}
	return ev, nil
}

// trustTierForScope は structured event の信頼段位マッピング。
// commander → trusted、human/admin → owner、agent → untrusted。
// system は server 内部生成専用で scope 経由では発生しない。
func trustTierForScope(s Scope) string {
	switch {
	case s.isHumanish():
		return "owner"
	case s == ScopeCommander:
		return "trusted"
	default:
		return "untrusted"
	}
}

// derivedTaintTx は derived_from に列挙された event のいずれかが tainted なら true。
// taint は派生に伝播する: 汚染された一次資料から構造化した event も汚染扱い。
func derivedTaintTx(ctx context.Context, tx *sql.Tx, derivedFrom []string) (bool, error) {
	for _, id := range derivedFrom {
		var t int
		err := tx.QueryRowContext(ctx,
			`SELECT tainted FROM work_events WHERE event_id = ?`, id).Scan(&t)
		if err == sql.ErrNoRows {
			continue // 存在しない参照は here では検査しない（refs は緩い）
		}
		if err != nil {
			return false, err
		}
		if t != 0 {
			return true, nil
		}
	}
	return false, nil
}

// checkSupersedable は supersede 可否を検査する (§9)。
// - raw note (kind=note|inbox) は supersede 不可（原文は一次資料）
// - redact event は supersede 不可
// - 自分の identity の structured event は agent でも可
// - 他 identity の event は human/admin のみ
func (w *Worklog) checkSupersedable(ctx context.Context, tx *sql.Tx, target string, in AppendInput) error {
	var kind, identity, targetProject string
	err := tx.QueryRowContext(ctx,
		`SELECT kind, identity, project FROM work_events WHERE event_id = ?`, target).Scan(&kind, &identity, &targetProject)
	if err != nil {
		return verr("supersede target not found")
	}
	if targetProject != in.Project {
		return verr("supersede target belongs to another project")
	}
	switch kind {
	case "note", "inbox":
		return verr("raw note events cannot be superseded (they are primary records)")
	case "redact":
		return verr("redact events cannot be superseded")
	}
	if identity == in.Identity {
		return nil
	}
	if in.Scope.isHumanish() {
		return nil
	}
	return verr("superseding another identity's event requires human/admin scope")
}

// fileClaim は file lock の現状態計算用の内部表現。
type fileClaim struct {
	Path      string
	Owner     string
	Session   string
	LastActTS time.Time
	Released  bool
}

// activeFileClaims は tx/DB から現在有効な claim を path ごとに返す。
// 期限切れは read 時に計算する (lease は状態を書き換えず時間で自然失効)。
func activeFileClaims(rows []*Event, now time.Time) map[string]*fileClaim {
	claims := map[string]*fileClaim{}
	for _, ev := range rows {
		path := payloadStr(ev.Payload, "path")
		if path == "" {
			continue
		}
		switch ev.Type {
		case "file.claimed":
			// advisory: 後の claim で上書きせず、同一 owner 系統のみ更新する。
			// 別 owner の claim は競合として残すため claims は path+owner 単位で管理すべきだが、
			// MVP では「最新の有効 claim」を代表として扱い、競合は conflict projection で別途出す。
			claims[path] = &fileClaim{Path: path, Owner: ev.Identity, Session: ev.SessionID, LastActTS: ev.Ts}
		case "file.heartbeat":
			if c, ok := claims[path]; ok && c.Owner == ev.Identity && c.Session == ev.SessionID {
				c.LastActTS = ev.Ts
			}
		case "file.released":
			if c, ok := claims[path]; ok {
				// owner 一致か force release なら解放
				if (c.Owner == ev.Identity && c.Session == ev.SessionID) || payloadBool(ev.Payload, "force") {
					c.Released = true
					delete(claims, path)
				}
			}
		}
	}
	// 期限切れの除去
	for p, c := range claims {
		if now.Sub(c.LastActTS) > FileLease {
			delete(claims, p)
		}
	}
	return claims
}

// checkFileOwnership は release/heartbeat の owner 検査。
// 有効な claim が自 identity+session のものでなければ失敗。
// force=true は admin/human のみ。
func (w *Worklog) checkFileOwnership(ctx context.Context, tx *sql.Tx, path string, in AppendInput, force bool) error {
	rows, err := w.loadEventsTx(ctx, tx, in.Project)
	if err != nil {
		return err
	}
	f := &folded{events: rows, supersede: buildSupersedeIndex(rows)}
	locks := w.projectLocks(f, w.clock.Now())
	owned := false
	anyActive := false
	for _, lv := range locks {
		if lv.Path != path {
			continue
		}
		anyActive = true
		if lv.Owner == in.Identity && lv.Session == in.SessionID {
			owned = true
		}
	}
	if owned {
		return nil
	}
	if force {
		if !in.Scope.isHumanish() {
			return verr("force release requires admin/human scope")
		}
		if anyActive {
			return nil
		}
	}
	if !anyActive {
		return verr("no active claim on %q (expired or never claimed)", path)
	}
	return verr("claim on %q is owned by another identity/session", path)
}

// checkHandoffAcceptable は offer の存在と未 accept を検査する。
func (w *Worklog) checkHandoffAcceptable(ctx context.Context, tx *sql.Tx, offerID, project, clientTaskID string) error {
	var typ, offerProject, payloadJSON string
	err := tx.QueryRowContext(ctx,
		`SELECT type, project, payload_json FROM work_events WHERE event_id = ?`, offerID).Scan(&typ, &offerProject, &payloadJSON)
	if err != nil {
		return verr("handoff offer not found")
	}
	if typ != "handoff.offered" {
		return verr("event %s is not a handoff offer", offerID)
	}
	if offerProject != project {
		return verr("handoff offer belongs to another project")
	}
	var offerPayload map[string]any
	if err := json.Unmarshal([]byte(payloadJSON), &offerPayload); err != nil {
		return err
	}
	offerTaskID := payloadStr(offerPayload, "task_id")
	if offerTaskID == "" {
		return verr("handoff offer has no task_id")
	}
	if clientTaskID != "" && clientTaskID != offerTaskID {
		return verr("handoff.accepted task_id does not match offer")
	}
	// supersede 済み offer は無効。accept 側の supersede は二重 accept 判定から除外し、
	// 誤 accept を supersede した後の正しい re-accept を許可する。
	var superseded int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM work_events WHERE type = 'event.superseded' AND supersedes = ?`, offerID).Scan(&superseded); err != nil {
		return err
	}
	if superseded > 0 {
		return verr("handoff offer %s is superseded", offerID)
	}
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM work_events acc
		 WHERE acc.type = 'handoff.accepted'
		 AND json_extract(acc.payload_json, '$.offer_event_id') = ?
		 AND NOT EXISTS (
		   SELECT 1 FROM work_events sup
		   WHERE sup.type = 'event.superseded' AND sup.supersedes = acc.event_id
		 )`, offerID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return verr("handoff %s already accepted", offerID)
	}
	return nil
}

// loadEventsTx は tx 内で event を読む（意味論検査が commit 前の状態を見るため）。
func (w *Worklog) loadEventsTx(ctx context.Context, tx *sql.Tx, project string) ([]*Event, error) {
	q := `SELECT ` + scanEventColumns + ` FROM work_events`
	args := []any{}
	if project != "" {
		q += ` WHERE project = ?`
		args = append(args, project)
	}
	q += ` ORDER BY seq ASC`
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEventRows(rows)
}

func scanEventRows(rows *sql.Rows) ([]*Event, error) {
	var out []*Event
	for rows.Next() {
		var ev Event
		var ts int64
		var payload, refs, derived string
		var validFrom, validTo sql.NullInt64
		var tainted int
		if err := rows.Scan(&ev.Seq, &ev.EventID, &ts, &ev.Project, &ev.Identity, &ev.SessionID,
			&ev.ActorAdvisory, &ev.Type, &ev.Kind, &payload, &refs, &derived,
			&ev.Supersedes, &ev.Redacts, &ev.PrevHash, &ev.Hash,
			&validFrom, &validTo, &ev.TrustTier, &tainted); err != nil {
			return nil, err
		}
		ev.Ts = time.UnixMilli(ts)
		scanBitemporal(&ev, validFrom, validTo, ev.TrustTier, tainted)
		if err := json.Unmarshal([]byte(payload), &ev.Payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(refs), &ev.Refs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(derived), &ev.DerivedFrom); err != nil {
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
