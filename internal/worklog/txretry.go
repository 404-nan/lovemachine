package worklog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// isSQLiteBusy は SQLITE_BUSY 相当のエラーかを判定する。
// modernc.org/sqlite は error 文字列に (SQLITE_BUSY) を含める。worklog の
// 既存 error wrapping の一部は %v で cause を落とすため、型判定だけでなく
// 文字列も見る。database is locked は同じ primary result code なので retry 対象。
func isSQLiteBusy(err error) bool {
	for e := err; e != nil; e = errors.Unwrap(e) {
		low := strings.ToLower(e.Error())
		if strings.Contains(low, "sqlite_busy") || strings.Contains(low, "database is locked") {
			return true
		}
	}
	return false
}

// withTxRetry は複数 writer が同じ SQLite file を開いたときの SQLITE_BUSY を
// kernel 内で吸収する。利用者へ busy error を返さないことが目的なので、
// validation error など busy 以外は1回目の error をそのまま返す。
func (w *Worklog) withTxRetry(ctx context.Context, op string, fn func(*sql.Tx) error) error {
	const maxAttempts = 30
	var last error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		tx, err := w.db.BeginTx(ctx, nil)
		if err == nil {
			err = fn(tx)
			if err != nil {
				_ = tx.Rollback()
			} else if err = tx.Commit(); err != nil {
				err = fmt.Errorf("commit %s: %w", op, err)
			}
		}
		if err == nil {
			return nil
		}
		if !isSQLiteBusy(err) {
			return err
		}
		last = err
		delay := time.Duration(attempt+1) * 5 * time.Millisecond
		if delay > 100*time.Millisecond {
			delay = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return fmt.Errorf("%s: database stayed busy after %d attempts: %w", op, maxAttempts, last)
}
