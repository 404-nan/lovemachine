package worklog

import (
	"context"
	"sort"
	"time"
)

// projection は全て work_events からの派生物であり、正本は event log。
// ここでは materialize せず read 時に fold する。rebuild は「event を読み直して
// fold し直す」ことと同値なので、再構築一致性は構造的に保証される (§12)。

// InboxItem は inbox projection の1件 (§12.1)。
type InboxItem struct {
	NoteEventID            string    `json:"note_event_id"`
	Kind                   string    `json:"kind"`
	Ts                     time.Time `json:"ts"`
	ValidFrom              *int64    `json:"valid_from,omitempty"` // unix秒
	Identity               string    `json:"identity"`
	Status                 string    `json:"status"` // raw|partly_structured|structured|duplicate|quarantined|redacted
	Excerpt                string    `json:"excerpt"`
	ScanStatus             string    `json:"scan_status"`
	InjectionWarning       bool      `json:"injection_warning"`
	DuplicateCount         int       `json:"duplicate_count"`
	LinkedStructuredEvents []string  `json:"linked_structured_events"`
	AgeMinutes             int       `json:"age_minutes"`
}

// InboxProjection は worklog_read_inbox の出力。
type InboxProjection struct {
	Project     string         `json:"project"`
	GeneratedAt time.Time      `json:"generated_at"`
	Counts      map[string]int `json:"counts"`
	Items       []*InboxItem   `json:"items"`
}

// TaskView は task projection の1件 (§12.2)。
type TaskView struct {
	TaskID           string    `json:"task_id"`
	Status           string    `json:"status"` // open|in_progress|blocked|completed
	OwnerSession     string    `json:"owner_session"`
	OwnerIdentity    string    `json:"owner_identity"`
	Title            string    `json:"title"`
	LastEventTS      time.Time `json:"last_event_ts"`
	ValidFrom        *int64    `json:"valid_from,omitempty"` // unix秒。effective event 側の最新 advisory
	DerivedFromNotes []string  `json:"derived_from_notes"`
	Trust            string    `json:"trust"` // 常に agent_reported。canonical ではない
	SupersededEvents []string  `json:"superseded_events,omitempty"`
	Role             string    `json:"role,omitempty"`
	Priority         string    `json:"priority,omitempty"`
	IntakeKind       string    `json:"intake_kind,omitempty"`
	Source           string    `json:"source,omitempty"`
	SourceChannel    string    `json:"source_channel,omitempty"`
	RiskTier         string    `json:"risk_tier,omitempty"`
	ApprovalState    string    `json:"approval_state,omitempty"`
	Assignee         string    `json:"assignee,omitempty"`
	Reviewed         bool      `json:"reviewed,omitempty"`
}

// SessionView は active session projection。
type SessionView struct {
	SessionID string    `json:"session_id"`
	Identity  string    `json:"identity"`
	Label     string    `json:"label,omitempty"`
	Goal      string    `json:"goal,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// LockView は file lock state の1件。
type LockView struct {
	Path      string    `json:"path"`
	Owner     string    `json:"owner"`
	Session   string    `json:"session"`
	ExpiresAt time.Time `json:"expires_at"`
	Conflict  bool      `json:"conflict"` // 同一 path に複数 owner の有効 claim
}

// HandoffView は handoff state の1件。
type HandoffView struct {
	OfferEventID   string    `json:"offer_event_id"`
	OfferedBy      string    `json:"offered_by"`
	OfferedAt      time.Time `json:"offered_at"`
	Accepted       bool      `json:"accepted"`
	AcceptEventID  string    `json:"accept_event_id,omitempty"`
	AcceptSession  string    `json:"accept_session,omitempty"`
	AcceptIdentity string    `json:"accept_identity,omitempty"`
}

// ConflictView は conflict projection の1件 (§12.3)。
type ConflictView struct {
	Subject    string   `json:"subject"`
	Events     []string `json:"events"`
	NoteRefs   []string `json:"note_refs"`
	Kind       string   `json:"kind"` // status_conflict|fact_conflict|duplicate_contradiction
	Resolution string   `json:"resolution"`
	NeedsHuman bool     `json:"needs_human"`
}

// StateProjection は work_get_state 相当。
type StateProjection struct {
	Project   string          `json:"project"`
	Tasks     []*TaskView     `json:"tasks"`
	Locks     []*LockView     `json:"locks"`
	Handoffs  []*HandoffView  `json:"handoffs"`
	Conflicts []*ConflictView `json:"conflicts"`
	Sessions  []*SessionView  `json:"sessions"`
}

// folded は fold 中間状態。
type folded struct {
	events     []*Event
	supersede  supersedeIndex
	redactions map[string]*redactionInfo
	links      []*structureLinkRow
}

type structureLinkRow struct {
	NoteEventID       string
	StructuredEventID string
	Relation          string
	Confidence        string
}

func (w *Worklog) loadLinks(ctx context.Context) ([]*structureLinkRow, error) {
	rows, err := w.db.QueryContext(ctx,
		`SELECT note_event_id, structured_event_id, relation, confidence FROM note_structure_links`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*structureLinkRow
	for rows.Next() {
		var l structureLinkRow
		if err := rows.Scan(&l.NoteEventID, &l.StructuredEventID, &l.Relation, &l.Confidence); err != nil {
			return nil, err
		}
		out = append(out, &l)
	}
	return out, rows.Err()
}

func (w *Worklog) fold(ctx context.Context, project string) (*folded, error) {
	events, err := w.loadEvents(ctx, project)
	if err != nil {
		return nil, err
	}
	links, err := w.loadLinks(ctx)
	if err != nil {
		return nil, err
	}
	return &folded{
		events:     events,
		supersede:  buildSupersedeIndex(events),
		redactions: buildRedactionIndex(events),
		links:      links,
	}, nil
}

// RebuildProjections は event log から projection を再構築する。
// projection は materialize していないので state との一致性は fold の冪等性で保証される。
// 再構築手順の実証用に独立して fold し直す経路として提供する。
func (w *Worklog) RebuildProjections(ctx context.Context, project string) (*StateProjection, *InboxProjection, error) {
	f, err := w.fold(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	return w.projectState(ctx, f, project), w.projectInbox(ctx, f, project), nil
}

// Inbox は inbox projection を返す。
func (w *Worklog) Inbox(ctx context.Context, project string) (*InboxProjection, error) {
	f, err := w.fold(ctx, project)
	if err != nil {
		return nil, err
	}
	return w.projectInbox(ctx, f, project), nil
}

// State は state projection を返す。
func (w *Worklog) State(ctx context.Context, project string) (*StateProjection, error) {
	f, err := w.fold(ctx, project)
	if err != nil {
		return nil, err
	}
	return w.projectState(ctx, f, project), nil
}

// projectInbox は §12.1 の status 判定で inbox projection を作る。
func (w *Worklog) projectInbox(ctx context.Context, f *folded, project string) *InboxProjection {
	now := w.clock.Now()
	out := &InboxProjection{
		Project:     project,
		GeneratedAt: now,
		Counts:      map[string]int{},
	}

	// duplicate_of の件数集計（representative note ごと）
	dupCount := map[string]int{}
	for _, ev := range f.events {
		if ev.Kind == "note" || ev.Kind == "inbox" {
			if dup := payloadStr(ev.Payload, "duplicate_of"); dup != "" {
				dupCount[dup]++
			}
		}
	}

	// note event ごとの link 集計
	linksByNote := map[string][]*structureLinkRow{}
	for _, l := range f.links {
		linksByNote[l.NoteEventID] = append(linksByNote[l.NoteEventID], l)
	}

	for _, ev := range f.events {
		if ev.Kind != "note" && ev.Kind != "inbox" {
			continue
		}
		obj, err := w.loadNoteObject(ctx, ev.EventID)
		if err != nil {
			continue // object を持たない capture event はあり得ないが防御的に skip
		}

		ri := f.redactions[ev.EventID]
		body := applyRedactionText(obj.Body, ri)
		redacted := ri != nil

		links := linksByNote[ev.EventID]
		var linkedIDs []string
		hasWeak := false
		hasStrong := false
		for _, l := range links {
			linkedIDs = append(linkedIDs, l.StructuredEventID)
			switch {
			case l.Confidence == "low" || l.Relation == "unclear":
				hasWeak = true
			case l.Relation == "primary" || l.Relation == "supporting":
				hasStrong = true
			}
		}
		// structured 判定: primary/supporting link があり、現在有効な supersede で否定されていない (§12.1)
		structuredOK := false
		if hasStrong {
			structuredOK = true
			for _, l := range links {
				if l.Relation != "primary" && l.Relation != "supporting" {
					continue
				}
				for _, sev := range f.events {
					if sev.EventID != l.StructuredEventID {
						continue
					}
					if _, wasSuperseded := effectiveEvent(f.supersede, sev); wasSuperseded {
						structuredOK = false
					}
				}
			}
		}

		var status string
		switch {
		case obj.ScanStatus == "quarantined":
			status = "quarantined"
		case redacted:
			status = "redacted"
		case payloadStr(ev.Payload, "duplicate_of") != "":
			status = "duplicate"
		case len(links) == 0:
			status = "raw"
		case structuredOK && !hasWeak:
			status = "structured"
		default:
			status = "partly_structured"
		}

		inj := obj.ScanStatus == "quarantined"
		if !inj {
			var n int
			_ = w.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM note_scan_findings WHERE object_hash = ? AND finding_type = 'injection'`,
				obj.ObjectHash).Scan(&n)
			inj = n > 0
		}

		// quarantined の本文は既定で出さない (§13)
		ex := excerpt(body)
		if obj.ScanStatus == "quarantined" {
			ex = ""
		}

		var validFrom *int64
		if ev.ValidFrom != nil {
			unix := ev.ValidFrom.Unix()
			validFrom = &unix
		}
		out.Items = append(out.Items, &InboxItem{
			NoteEventID:            ev.EventID,
			Kind:                   ev.Kind,
			Ts:                     ev.Ts,
			ValidFrom:              validFrom,
			Identity:               ev.Identity,
			Status:                 status,
			Excerpt:                ex,
			ScanStatus:             obj.ScanStatus,
			InjectionWarning:       inj,
			DuplicateCount:         dupCount[ev.EventID],
			LinkedStructuredEvents: linkedIDs,
			AgeMinutes:             int(now.Sub(ev.Ts).Minutes()),
		})
		out.Counts[status]++
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].Ts.Before(out.Items[j].Ts) })
	return out
}

// projectState は task/lock/handoff/conflict projection を fold する。
func (w *Worklog) projectState(ctx context.Context, f *folded, project string) *StateProjection {
	now := w.clock.Now()
	out := &StateProjection{Project: project}

	// --- tasks ---
	type taskAcc struct {
		view       *TaskView
		superseded []string
		completed  *Event
		laterWork  *Event
	}
	tasks := map[string]*taskAcc{}
	var taskOrder []string

	// handoff accept → task owner の引き継ぎ先を先に集める
	type acceptInfo struct {
		session  string
		identity string
		ts       time.Time
	}
	acceptByOffer := map[string]acceptInfo{}
	for _, ev := range f.events {
		if ev.Type == "handoff.accepted" {
			offer := payloadStr(ev.Payload, "offer_event_id")
			acceptByOffer[offer] = acceptInfo{ev.SessionID, ev.Identity, ev.Ts}
		}
	}

	for _, ev := range f.events {
		switch ev.Type {
		case "task.started", "task.progress", "task.blocked", "task.unblocked", "task.completed", "task.reviewed":
		default:
			continue
		}
		eff, wasSuperseded := effectiveEvent(f.supersede, ev)
		taskID := payloadStr(ev.Payload, "task_id")
		if taskID == "" {
			continue
		}
		acc := tasks[taskID]
		if acc == nil {
			acc = &taskAcc{view: &TaskView{TaskID: taskID, Status: "open", Trust: "agent_reported"}}
			tasks[taskID] = acc
			taskOrder = append(taskOrder, taskID)
		}
		// derived_from_notes は supersede されていても記録として残す
		acc.view.DerivedFromNotes = unionStrings(acc.view.DerivedFromNotes, ev.DerivedFrom)
		if wasSuperseded {
			acc.superseded = append(acc.superseded, ev.EventID)
			continue // supersede された event は状態に効かない（newest wins）
		}
		_ = eff
		v := acc.view
		v.LastEventTS = ev.Ts
		if ev.ValidFrom != nil {
			unix := ev.ValidFrom.Unix()
			v.ValidFrom = &unix
		}
		if ri := f.redactions[ev.EventID]; ri != nil && ri.WholeBody {
			continue
		}
		if t := payloadStr(ev.Payload, "title"); t != "" {
			if ri := f.redactions[ev.EventID]; ri != nil {
				t = applyRedactionText(t, ri)
			}
			v.Title = t
		}
		for _, k := range []string{"role", "priority", "intake_kind", "source", "source_channel", "risk_tier", "approval_state", "assignee"} {
			val := payloadStr(ev.Payload, k)
			if val == "" {
				continue
			}
			switch k {
			case "role":
				v.Role = val
			case "priority":
				v.Priority = val
			case "intake_kind":
				v.IntakeKind = val
			case "source":
				v.Source = val
			case "source_channel":
				v.SourceChannel = val
			case "risk_tier":
				v.RiskTier = val
			case "approval_state":
				v.ApprovalState = val
			case "assignee":
				v.Assignee = val
			}
		}
		switch ev.Type {
		case "task.started", "task.progress", "task.unblocked":
			if v.Status != "completed" {
				v.Status = "in_progress"
			} else {
				acc.laterWork = ev
			}
			if v.OwnerSession == "" {
				v.OwnerSession = ev.SessionID
				v.OwnerIdentity = ev.Identity
			}
		case "task.blocked":
			if v.Status != "completed" {
				v.Status = "blocked"
			} else {
				acc.laterWork = ev
			}
		case "task.completed":
			if v.Status == "completed" {
				acc.laterWork = ev // 二重完了報告も矛盾
			}
			v.Status = "completed"
			acc.completed = ev
		case "task.reviewed":
			if payloadStr(ev.Payload, "verdict") == "pass" && ev.Identity != v.OwnerIdentity {
				v.Reviewed = true
			}
		}
		if v.OwnerSession == "" {
			v.OwnerSession = ev.SessionID
			v.OwnerIdentity = ev.Identity
		}
	}

	// handoff accept による owner 引き継ぎ
	for _, ev := range f.events {
		if ev.Type != "handoff.accepted" {
			continue
		}
		if _, sup := effectiveEvent(f.supersede, ev); sup {
			continue
		}
		taskID := payloadStr(ev.Payload, "task_id")
		if taskID == "" {
			continue
		}
		if acc, ok := tasks[taskID]; ok {
			acc.view.OwnerSession = ev.SessionID
			acc.view.OwnerIdentity = ev.Identity
		}
	}

	for _, id := range taskOrder {
		acc := tasks[id]
		acc.view.SupersededEvents = acc.superseded
		out.Tasks = append(out.Tasks, acc.view)
		// 完了後に blocked/progress が効いている task は status_conflict
		if acc.completed != nil && acc.laterWork != nil && acc.laterWork.Seq > acc.completed.Seq {
			out.Conflicts = append(out.Conflicts, &ConflictView{
				Subject:    "task " + id + " completion",
				Events:     []string{acc.completed.EventID, acc.laterWork.EventID},
				NoteRefs:   acc.view.DerivedFromNotes,
				Kind:       "status_conflict",
				Resolution: "unresolved",
				NeedsHuman: true,
			})
		}
	}
	sort.Slice(out.Tasks, func(i, j int) bool { return out.Tasks[i].TaskID < out.Tasks[j].TaskID })

	// --- file locks（競合検出つき）---
	out.Locks = w.projectLocks(f, now)

	// --- handoffs ---
	handoffs := map[string]*HandoffView{}
	var hoOrder []string
	for _, ev := range f.events {
		switch ev.Type {
		case "handoff.offered":
			if _, sup := effectiveEvent(f.supersede, ev); sup {
				continue
			}
			handoffs[ev.EventID] = &HandoffView{
				OfferEventID: ev.EventID,
				OfferedBy:    ev.Identity,
				OfferedAt:    ev.Ts,
			}
			hoOrder = append(hoOrder, ev.EventID)
		case "handoff.accepted":
			if _, sup := effectiveEvent(f.supersede, ev); sup {
				continue
			}
			offer := payloadStr(ev.Payload, "offer_event_id")
			if h, ok := handoffs[offer]; ok {
				h.Accepted = true
				h.AcceptEventID = ev.EventID
				h.AcceptSession = ev.SessionID
				h.AcceptIdentity = ev.Identity
			}
		}
	}
	for _, id := range hoOrder {
		out.Handoffs = append(out.Handoffs, handoffs[id])
	}

	// --- contradicting links → duplicate_contradiction ---
	seenContr := map[string]bool{}
	for _, l := range f.links {
		if l.Relation != "contradicting" {
			continue
		}
		key := l.NoteEventID + "/" + l.StructuredEventID
		if seenContr[key] {
			continue
		}
		seenContr[key] = true
		out.Conflicts = append(out.Conflicts, &ConflictView{
			Subject:    "contradicting structure of note " + l.NoteEventID,
			Events:     []string{l.StructuredEventID},
			NoteRefs:   []string{l.NoteEventID},
			Kind:       "duplicate_contradiction",
			Resolution: "unresolved",
			NeedsHuman: true,
		})
	}

	// active sessions (ended_at IS NULL)
	rows, err := w.db.QueryContext(ctx, `SELECT session_id, identity, COALESCE(label,''), COALESCE(goal,''), created_at FROM work_sessions WHERE ended_at IS NULL ORDER BY created_at ASC`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var sv SessionView
			var created int64
			if err := rows.Scan(&sv.SessionID, &sv.Identity, &sv.Label, &sv.Goal, &created); err == nil {
				sv.CreatedAt = time.UnixMilli(created)
				out.Sessions = append(out.Sessions, &sv)
			}
		}
	}

	return out
}

// projectLocks は lock state を計算する。lease 期限は read 時に計算し、
// 期限切れ claim は自動的に消える（失効イベントは書かない）。
func (w *Worklog) projectLocks(f *folded, now time.Time) []*LockView {
	// path ごとに owner+session 単位の有効 claim を集める
	type key struct {
		path, owner, session string
	}
	active := map[key]time.Time{}
	released := map[key]bool{}
	seenOrder := map[key]bool{}
	var order []key
	mark := func(k key, ts time.Time) {
		if !seenOrder[k] {
			seenOrder[k] = true
			order = append(order, k)
		}
		active[k] = ts
	}
	for _, ev := range f.events {
		if _, sup := effectiveEvent(f.supersede, ev); sup {
			continue
		}
		path := payloadStr(ev.Payload, "path")
		if path == "" {
			continue
		}
		k := key{path, ev.Identity, ev.SessionID}
		switch ev.Type {
		case "file.claimed":
			// release後の再claimは新しいepochとして有効にする。
			delete(released, k)
			mark(k, ev.Ts)
		case "file.heartbeat":
			if !released[k] {
				if _, ok := active[k]; ok {
					mark(k, ev.Ts)
				}
			}
		case "file.released":
			// owner 一致 release か force release で該当 claim を潰す
			if payloadBool(ev.Payload, "force") {
				for kk := range active {
					if kk.path == path {
						delete(active, kk)
						released[kk] = true
					}
				}
			} else {
				delete(active, k)
				released[k] = true
			}
		}
	}
	var out []*LockView
	for _, k := range order {
		last, ok := active[k]
		if !ok {
			continue
		}
		exp := last.Add(FileLease)
		if now.After(exp) {
			continue // lease 期限切れ → 自動失効
		}
		out = append(out, &LockView{
			Path: k.path, Owner: k.owner, Session: k.session, ExpiresAt: exp,
		})
	}
	// 同一 path に複数 owner がいれば conflict フラグ
	byPath := map[string]int{}
	for _, lv := range out {
		byPath[lv.Path]++
	}
	for _, lv := range out {
		if byPath[lv.Path] > 1 {
			lv.Conflict = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func unionStrings(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range a {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range b {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
