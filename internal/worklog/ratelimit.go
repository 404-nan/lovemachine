package worklog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrQuarantined は quarantine された identity からの write 拒否 (§17)。
var ErrQuarantined = errors.New("worklog: identity is quarantined; writes rejected, reads allowed")

// ErrRateLimited は write rate limit 超過。
var ErrRateLimited = errors.New("worklog: write rate limit exceeded")

// checkWriteAllowed は identity の quarantine / rate limit を検査する。
// カウントは work_events から直接行う（正本がすでに append-only の write 記録なので
// 別表を二重正本にしない）。
func (w *Worklog) checkWriteAllowed(ctx context.Context, identity string) error {
	return w.checkWriteAllowedN(ctx, identity, 1)
}

// checkWriteAllowedN は cost 件分の write budget を事前検査する。batchは全件分をatomicに数える。
func (w *Worklog) checkWriteAllowedN(ctx context.Context, identity string, cost int) error {
	var n int
	err := w.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM worklog_quarantined_identities WHERE identity = ?`, identity).Scan(&n)
	if err != nil {
		return fmt.Errorf("check quarantine: %w", err)
	}
	if n > 0 {
		return ErrQuarantined
	}
	if w.WritesPerDayLimit > 0 {
		dayStart := time.Date(w.clock.Now().Year(), w.clock.Now().Month(), w.clock.Now().Day(), 0, 0, 0, 0, w.clock.Now().Location()).UnixMilli()
		var cnt int
		if err := w.db.QueryRowContext(ctx,
			`SELECT (SELECT COUNT(*) FROM work_events WHERE identity = ? AND ts >= ?)
			 + (SELECT COUNT(*) FROM work_acks WHERE identity = ? AND ts >= ?)`, identity, dayStart, identity, dayStart).Scan(&cnt); err != nil {
			return fmt.Errorf("check daily rate: %w", err)
		}
		if cnt+cost > w.WritesPerDayLimit {
			return ErrRateLimited
		}
	}
	if w.WritesPerHourLimit > 0 {
		if cost < 1 {
			cost = 1
		}
		since := w.clock.Now().UnixMilli() - 3600_000
		var cnt int
		if err := w.db.QueryRowContext(ctx,
			`SELECT (SELECT COUNT(*) FROM work_events WHERE identity = ? AND ts >= ?)
			 + (SELECT COUNT(*) FROM work_acks WHERE identity = ? AND ts >= ?)`, identity, since, identity, since).Scan(&cnt); err != nil {
			return fmt.Errorf("check rate: %w", err)
		}
		if cnt+cost > w.WritesPerHourLimit {
			return ErrRateLimited
		}
	}
	return nil
}

// noteFingerprintRepeat は同一 normalized_hash の反復投入を数え、
// 閾値を超えたら identity を quarantine する (§17 raw note大量投入/commander暴走)。
func (w *Worklog) noteFingerprintRepeat(ctx context.Context, identity, project, normHash string) {
	if w.RepeatFingerprintLimit <= 0 {
		return
	}
	var cnt int
	if err := w.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM raw_note_objects o JOIN work_events e ON e.event_id = o.event_id
		 WHERE o.project = ? AND o.normalized_hash = ? AND e.identity = ?`,
		project, normHash, identity).Scan(&cnt); err != nil {
		return
	}
	if cnt >= w.RepeatFingerprintLimit {
		_, _ = w.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO worklog_quarantined_identities (identity, reason, created_at)
			 VALUES (?,?,?)`,
			identity, "repeated same-fingerprint note capture", w.clock.Now().UnixMilli())
	}
}

// IsQuarantined は identity が quarantine されているか返す（read 側の表示用）。
func (w *Worklog) IsQuarantined(ctx context.Context, identity string) (bool, error) {
	var n int
	err := w.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM worklog_quarantined_identities WHERE identity = ?`, identity).Scan(&n)
	return n > 0, err
}

// jsonUnmarshalStr は文字列版 json.Unmarshal の短縮 helper。
func jsonUnmarshalStr(s string, v any) error {
	return json.Unmarshal([]byte(s), v)
}
