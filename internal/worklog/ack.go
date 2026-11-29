package worklog

import (
	"context"
	"database/sql"
	"fmt"
)

// ackStatuses は work_acks.status の許可値。
var ackStatuses = map[string]bool{
	"seen": true, "done": true, "dismissed": true, "snoozed": true,
}

// AckInput は work_ack 相当の入力。
type AckInput struct {
	TargetEventID string
	Status        string // seen|done|dismissed|snoozed
	Identity      string
	Note          string
	Scope         Scope  // empty はkernel直結test互換でhuman扱い
	Project       string // required。target projectと一致必須
}

// Ack は項目の ack を append-only で記録する。
func (w *Worklog) Ack(ctx context.Context, in AckInput) error {
	if !ackStatuses[in.Status] {
		return verr("unknown ack status %q", in.Status)
	}
	if in.TargetEventID == "" {
		return verr("target_event_id is required")
	}
	if in.Identity == "" {
		return verr("identity is required")
	}
	if err := validateProjectName(in.Project); err != nil {
		return err
	}
	if err := w.checkWriteAllowed(ctx, in.Identity); err != nil {
		return err
	}
	var err error
	if in.Note, err = sanitizeFreeform("ack note", in.Note); err != nil {
		return err
	}
	scope := in.Scope
	if scope == "" {
		scope = ScopeHuman
	}
	var targetType, targetIdentity, targetProject string
	if err := w.db.QueryRowContext(ctx,
		`SELECT type, identity, project FROM work_events WHERE event_id = ?`, in.TargetEventID).Scan(&targetType, &targetIdentity, &targetProject); err != nil {
		return verr("ack target event not found")
	}
	if in.Project != "" && targetProject != in.Project {
		return verr("ack target belongs to another project")
	}
	// workerが自分のcompletionをdone ackしても independent review にはならない。
	if targetType == "task.completed" && targetIdentity == in.Identity && in.Status == "done" && !scope.isHumanish() && scope != ScopeCommander {
		return verr("worker cannot done-ack its own completion; independent task.reviewed is required")
	}
	return w.withTxRetry(ctx, "ack", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO work_acks (target_event_id, status, identity, ts, note) VALUES (?,?,?,?,?)`,
			in.TargetEventID, in.Status, in.Identity, w.clock.Now().UnixMilli(), in.Note); err != nil {
			return fmt.Errorf("insert ack: %w", err)
		}
		return nil
	})
}

// ackMap は target event ごとの最新 ack status を返す。
func (w *Worklog) ackMap(ctx context.Context) (map[string]string, error) {
	rows, err := w.db.QueryContext(ctx,
		`SELECT target_event_id, status FROM work_acks ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out[id] = st // append-only なので後勝ちで最新
	}
	return out, rows.Err()
}
