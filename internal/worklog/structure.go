package worklog

import (
	"context"
	"database/sql"
	"fmt"
)

// StructureInput は worklog_structure_notes 相当の入力 (§15)。
type StructureInput struct {
	Project          string
	Identity         string
	SessionID        string
	Scope            Scope
	NoteEventIDs     []string
	Mode             string // triage|task_update|handoff|duplicate_merge|conflict_mark
	StructuredEvents []*ClientEvent
	Links            []StructureLink
}

// StructureLink は note と structured event の linkage。
// StructuredEventIndex は StructuredEvents の index。
type StructureLink struct {
	NoteEventID          string
	StructuredEventIndex int
	Relation             string // primary|supporting|duplicate|contradicting|unclear
	Confidence           string // low|medium|high
}

// StructureResult は構造化結果。
type StructureResult struct {
	CreatedEventIDs []string
}

var structureModes = map[string]bool{
	"triage": true, "task_update": true, "handoff": true,
	"duplicate_merge": true, "conflict_mark": true,
}

var linkRelations = map[string]bool{
	"primary": true, "supporting": true, "duplicate": true,
	"contradicting": true, "unclear": true,
}

var linkConfidences = map[string]bool{"low": true, "medium": true, "high": true}

// StructureNotes は司令塔 scope 専用の一括構造化。
// structured events と link rows を1トランザクションで commit し、
// 途中失敗では partial link を残さない (§15, §17)。
func (w *Worklog) StructureNotes(ctx context.Context, in StructureInput) (*StructureResult, error) {
	// 司令塔 scope のみ。admin/human も司令塔の上位として許可。
	if in.Scope != ScopeCommander && !in.Scope.isHumanish() {
		return nil, verr("structure_notes requires commander scope")
	}
	if err := validateProjectName(in.Project); err != nil {
		return nil, err
	}
	if !structureModes[in.Mode] {
		return nil, verr("unknown mode %q", in.Mode)
	}
	if len(in.NoteEventIDs) == 0 {
		return nil, verr("note_event_ids is required")
	}
	if len(in.StructuredEvents) == 0 {
		return nil, verr("structured_events is required")
	}
	if err := w.requireSession(ctx, in.SessionID, in.Identity); err != nil {
		return nil, err
	}
	if err := w.checkWriteAllowedN(ctx, in.Identity, len(in.StructuredEvents)); err != nil {
		return nil, err
	}

	noteSet := map[string]bool{}
	for _, id := range in.NoteEventIDs {
		// note ids は kind=note|inbox でなければならない (§15 server validation)。
		var kind, noteProject string
		err := w.db.QueryRowContext(ctx,
			`SELECT kind, project FROM work_events WHERE event_id = ?`, id).Scan(&kind, &noteProject)
		if err != nil {
			return nil, verr("note event %q not found", id)
		}
		if kind != "note" && kind != "inbox" {
			return nil, verr("note event %q has kind %q, must be note or inbox", id, kind)
		}
		if noteProject != in.Project {
			return nil, verr("note event %q belongs to another project", id)
		}
		noteSet[id] = true
	}

	// structured events の事前検証
	for i, se := range in.StructuredEvents {
		if se == nil {
			return nil, verr("structured_events[%d] is null", i)
		}
		kind, err := validateTypeKind(se.Type, se.Kind)
		if err != nil {
			return nil, fmt.Errorf("structured_events[%d]: %w", i, err)
		}
		// note/inbox/supersede/redact は構造化出力に使えない (§15)
		switch kind {
		case "note", "inbox", "supersede", "redact":
			return nil, verr("structured_events[%d]: kind %q not allowed in structure output", i, kind)
		}
		if err := validateScope(in.Scope, kind); err != nil {
			return nil, err
		}
		if err := validateStructuredPayload(se.Type, se.Payload); err != nil {
			return nil, fmt.Errorf("structured_events[%d]: %w", i, err)
		}
		if err := sanitizeClientEvent(se); err != nil {
			return nil, fmt.Errorf("structured_events[%d]: %w", i, err)
		}
		// derived_from は input note ids の subset で空禁止 (§15, §19-6)。
		if len(se.DerivedFrom) == 0 {
			return nil, verr("structured_events[%d]: derived_from is required when structuring notes", i)
		}
		for _, d := range se.DerivedFrom {
			if !noteSet[d] {
				return nil, verr("structured_events[%d]: derived_from %q is not in note_event_ids", i, d)
			}
		}
	}

	// links の事前検証（index/relation/confidence のみ。note id の存在は FK に委ね、
	// transaction rollback の DB レベル実証を可能にする）
	for i, l := range in.Links {
		if l.StructuredEventIndex < 0 || l.StructuredEventIndex >= len(in.StructuredEvents) {
			return nil, verr("links[%d]: structured_event_index out of range", i)
		}
		if !linkRelations[l.Relation] {
			return nil, verr("links[%d]: unknown relation %q", i, l.Relation)
		}
		if !linkConfidences[l.Confidence] {
			return nil, verr("links[%d]: unknown confidence %q", i, l.Confidence)
		}
	}

	if len(in.Links) == 0 {
		// clientがlinksを省略した場合はserverがderived_fromから linkage を生成する。
		// successなのにnoteがrawのまま残る状態を作らないため。
		for i, se := range in.StructuredEvents {
			for _, noteID := range se.DerivedFrom {
				in.Links = append(in.Links, StructureLink{NoteEventID: noteID, StructuredEventIndex: i, Relation: "primary", Confidence: "medium"})
			}
		}
		if len(in.Links) == 0 && len(in.StructuredEvents) > 0 {
			for _, noteID := range in.NoteEventIDs {
				in.Links = append(in.Links, StructureLink{NoteEventID: noteID, StructuredEventIndex: 0, Relation: "primary", Confidence: "medium"})
			}
		}
	}
	linked := map[string]bool{}
	for i, l := range in.Links {
		if !noteSet[l.NoteEventID] {
			return nil, verr("links[%d]: note_event_id is not in note_event_ids", i)
		}
		linked[l.NoteEventID] = true
	}
	for _, id := range in.NoteEventIDs {
		if !linked[id] {
			return nil, verr("note_event_id %q has no structure link", id)
		}
	}

	var created []string
	if err := w.withTxRetry(ctx, "structure", func(tx *sql.Tx) error {
		created = make([]string, 0, len(in.StructuredEvents))
		for _, se := range in.StructuredEvents {
			kind, _ := validateTypeKind(se.Type, se.Kind)
			ev, err := w.appendValidatedTx(ctx, tx, AppendInput{
				Project:   in.Project,
				Identity:  in.Identity,
				SessionID: in.SessionID,
				Scope:     in.Scope,
			}, se, kind)
			if err != nil {
				return err
			}
			created = append(created, ev.EventID)
		}

		// link rows。created_by_event_id は batch 先頭 event を使う。
		batchID := created[0]
		for _, l := range in.Links {
			if _, err := tx.ExecContext(ctx, `INSERT INTO note_structure_links
				(note_event_id, structured_event_id, relation, confidence, created_by_event_id)
				VALUES (?,?,?,?,?)`,
				l.NoteEventID, created[l.StructuredEventIndex], l.Relation, l.Confidence, batchID); err != nil {
				return fmt.Errorf("insert structure link: %w", err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &StructureResult{CreatedEventIDs: created}, nil
}
