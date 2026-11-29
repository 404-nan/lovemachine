package worklog

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/404-nan/lovemachine/internal/store"
)

// SessionInput は session 開始入力。ClientSessionID は advisory であり採用しない。
type SessionInput struct {
	Identity        string // server 認証済み identity
	Label           string // advisory
	Goal            string // advisory
	ClientSessionID string // client 申告。必ず無視する
}

// Session は server 発行 session。
type Session struct {
	SessionID string
	Identity  string
	Label     string
	Goal      string
	CreatedAt time.Time
}

// StartSession は推測困難な server 発行 session id を作る。
// client 指定の session id は一切使わない (§7.1)。
func (w *Worklog) StartSession(ctx context.Context, in SessionInput) (*Session, error) {
	if in.Identity == "" {
		return nil, verr("identity is required")
	}
	if err := w.checkWriteAllowed(ctx, in.Identity); err != nil {
		return nil, err
	}
	var err error
	if in.Label, err = sanitizeFreeform("session label", in.Label); err != nil {
		return nil, err
	}
	if in.Goal, err = sanitizeFreeform("session goal", in.Goal); err != nil {
		return nil, err
	}
	id, err := store.NewIDAt(w.clock.Now())
	if err != nil {
		return nil, err
	}
	now := w.clock.Now().UnixMilli()
	if err := w.withTxRetry(ctx, "session", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO work_sessions (session_id, label, goal, identity, created_at) VALUES (?,?,?,?,?)`,
			id, in.Label, in.Goal, in.Identity, now); err != nil {
			return fmt.Errorf("insert session: %w", err)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &Session{
		SessionID: id,
		Identity:  in.Identity,
		Label:     in.Label,
		Goal:      in.Goal,
		CreatedAt: time.UnixMilli(now),
	}, nil
}

// endSessionTx は session.ended イベントに伴い ended_at を埋める。
// work_sessions は append-only ではない（状態表）ので update してよい。
// 必ず呼び出し元の tx を使う（MaxOpenConns=1 で db 直接実行はデッドロックする）。
func (w *Worklog) endSessionTx(ctx context.Context, tx *sql.Tx, sessionID string) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE work_sessions SET ended_at = ? WHERE session_id = ? AND ended_at IS NULL`,
		w.clock.Now().UnixMilli(), sessionID)
	return err
}

// requireSession は session の存在と identity 一致を確認する。
func (w *Worklog) requireSession(ctx context.Context, sessionID, identity string) error {
	var owner string
	var endedAt any
	err := w.db.QueryRowContext(ctx,
		`SELECT identity, ended_at FROM work_sessions WHERE session_id = ?`, sessionID).Scan(&owner, &endedAt)
	if err != nil {
		return verr("unknown session %q", sessionID)
	}
	if owner != identity {
		return verr("session %q belongs to another identity", sessionID)
	}
	if endedAt != nil {
		return verr("session %q already ended", sessionID)
	}
	return nil
}
