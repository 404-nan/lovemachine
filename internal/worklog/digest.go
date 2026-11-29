package worklog

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Briefing は work_get_briefing 相当の出力 (v3 §7.6)。
type Briefing struct {
	Project              string          `json:"project"`
	GeneratedAt          time.Time       `json:"generated_at"`
	UnansweredHumanInput []*InboxItem    `json:"unanswered_human_input"`
	Blocked              []*TaskView     `json:"blocked"`
	DoneUnreviewed       []*TaskView     `json:"done_unreviewed"`
	InboxCounts          map[string]int  `json:"inbox_counts"`
	StaleTasks           []*TaskView     `json:"stale_tasks"`
	StaleLocks           []*LockView     `json:"stale_locks"`
	OpenHandoffs         []*HandoffView  `json:"open_handoffs"`
	Conflicts            []*ConflictView `json:"conflicts"`
	InboxItems           []*InboxItem    `json:"inbox_items"`
	ApprovalQueue        []*TaskView     `json:"approval_queue"`
	DueSoon              []*TaskView     `json:"due_soon"`
	ReviewFollowups      []*TaskView     `json:"review_followups"`
}

// staleThreshold は stale 判定。24h 動きがなければ stale。
const staleThreshold = 24 * time.Hour

// Briefing は司令塔/人間向け briefing boxes を計算する。
func (w *Worklog) Briefing(ctx context.Context, project string) (*Briefing, error) {
	f, err := w.fold(ctx, project)
	if err != nil {
		return nil, err
	}
	state := w.projectState(ctx, f, project)
	inbox := w.projectInbox(ctx, f, project)
	acks, err := w.ackMap(ctx)
	if err != nil {
		return nil, err
	}
	now := w.clock.Now()

	b := &Briefing{
		Project:     project,
		GeneratedAt: now,
		InboxCounts: inbox.Counts,
		Conflicts:   state.Conflicts,
		InboxItems:  inbox.Items,
	}

	for _, item := range inbox.Items {
		// human-input でまだ構造化も ack もされていないものは unanswered
		ev, err := w.loadEvent(ctx, item.NoteEventID)
		if err != nil {
			continue
		}
		if payloadStr(ev.Payload, "capture_kind") != "human-input" {
			continue
		}
		if item.Status != "raw" {
			continue
		}
		if st := acks[item.NoteEventID]; st == "done" || st == "dismissed" {
			continue
		}
		b.UnansweredHumanInput = append(b.UnansweredHumanInput, item)
	}

	for _, t := range state.Tasks {
		switch t.Status {
		case "blocked":
			if acks[t.TaskID] != "done" {
				b.Blocked = append(b.Blocked, t)
			}
		case "completed":
			// done-unreviewed は独立 reviewer の task.reviewed pass だけが消す。
			// worker/human の ack は整理用であって review ではない。
			if !t.Reviewed {
				b.DoneUnreviewed = append(b.DoneUnreviewed, t)
			}
		}
		if t.ApprovalState == "pending" {
			b.ApprovalQueue = append(b.ApprovalQueue, t)
		}
		if t.Status != "completed" && now.Sub(t.LastEventTS) > staleThreshold {
			b.StaleTasks = append(b.StaleTasks, t)
		}
	}

	// due_at はpayloadからprojectionへまだ持ち出していないため、近期限taskは event payload を直接見る。
	for _, ev := range f.events {
		if ev.Type != "task.started" && ev.Type != "task.progress" {
			continue
		}
		dueRaw, ok := ev.Payload["due_at"].(string)
		if !ok || dueRaw == "" {
			continue
		}
		due, err := time.Parse(time.RFC3339, dueRaw)
		if err != nil || due.Before(now) || due.After(now.Add(72*time.Hour)) {
			continue
		}
		taskID := payloadStr(ev.Payload, "task_id")
		for _, t := range state.Tasks {
			if t.TaskID == taskID {
				b.DueSoon = append(b.DueSoon, t)
			}
		}
	}

	for _, lv := range state.Locks {
		// lease の残り半分を切った lock は stale 候補として可視化
		if lv.ExpiresAt.Sub(now) < FileLease/2 {
			b.StaleLocks = append(b.StaleLocks, lv)
		}
	}

	for _, h := range state.Handoffs {
		if !h.Accepted {
			b.OpenHandoffs = append(b.OpenHandoffs, h)
		}
	}
	// fail review はfollowupとして出す。
	for _, ev := range f.events {
		if ev.Type != "task.reviewed" || payloadStr(ev.Payload, "verdict") != "fail" {
			continue
		}
		taskID := payloadStr(ev.Payload, "task_id")
		for _, t := range state.Tasks {
			if t.TaskID == taskID {
				b.ReviewFollowups = append(b.ReviewFollowups, t)
			}
		}
	}
	return b, nil
}

// Digest は worklog_digest 相当の人間向けテキスト (§13)。
// 未整理を隠さず、quarantined 本文は出さず、excerpt は redaction 適用後160字まで。
func (w *Worklog) Digest(ctx context.Context, project string) (string, error) {
	return w.DigestFiltered(ctx, project, DigestFilters{})
}

// DigestFilters は v3 digest filter。kind/source/thread はprojection上の表示対象を絞る。
type DigestFilters struct {
	Since   string
	Kinds   []string
	Sources []string
	Thread  string
}

func (w *Worklog) DigestFiltered(ctx context.Context, project string, filters DigestFilters) (string, error) {
	f, err := w.fold(ctx, project)
	if err != nil {
		return "", err
	}
	state := w.projectState(ctx, f, project)
	inbox := w.projectInbox(ctx, f, project)
	if filters.Since != "" {
		var since time.Time
		if ts, err := time.Parse(time.RFC3339, filters.Since); err == nil {
			since = ts
		} else if unix, err := strconv.ParseInt(filters.Since, 10, 64); err == nil {
			since = time.Unix(unix, 0)
		}
		if !since.IsZero() {
			items := inbox.Items[:0]
			for _, it := range inbox.Items {
				if !it.Ts.Before(since) {
					items = append(items, it)
				}
			}
			inbox.Items = items
		}
	}
	if len(filters.Kinds) > 0 {
		allowed := map[string]bool{}
		for _, k := range filters.Kinds {
			allowed[k] = true
		}
		items := inbox.Items[:0]
		for _, it := range inbox.Items {
			if allowed[it.Kind] {
				items = append(items, it)
			}
		}
		inbox.Items = items
	}

	if len(filters.Sources) > 0 {
		allowed := map[string]bool{}
		for _, src := range filters.Sources {
			allowed[src] = true
		}
		tasks := state.Tasks[:0]
		for _, t := range state.Tasks {
			if allowed[t.Source] {
				tasks = append(tasks, t)
			}
		}
		state.Tasks = tasks
	}
	if filters.Thread != "" {
		tasks := state.Tasks[:0]
		for _, t := range state.Tasks {
			if t.TaskID == filters.Thread || strings.Contains(t.Title, filters.Thread) {
				tasks = append(tasks, t)
			}
		}
		state.Tasks = tasks
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s 現在地\n\n", project)

	// 未整理メモセクション
	fmt.Fprintf(&sb, "## 未整理メモ (raw %d, partly %d, quarantined %d)\n",
		inbox.Counts["raw"], inbox.Counts["partly_structured"], inbox.Counts["quarantined"])
	for _, item := range inbox.Items {
		if item.Status != "raw" && item.Status != "partly_structured" && item.Status != "quarantined" && item.Status != "redacted" {
			continue
		}
		ts := item.Ts.Format("15:04")
		validFrom := ""
		if item.ValidFrom != nil {
			validFrom = fmt.Sprintf(" valid_from=%d", *item.ValidFrom)
		}
		if item.ScanStatus == "quarantined" {
			fmt.Fprintf(&sb, "- [quarantined] %s %s: injection警告のため本文非表示 (%s %s%s)\n",
				ts, item.Identity, item.Kind, item.NoteEventID, validFrom)
			continue
		}
		fmt.Fprintf(&sb, "- [%s] %s %s: 「%s」(note %s%s)\n",
			item.Status, ts, item.Identity, item.Excerpt, item.NoteEventID, validFrom)
	}
	sb.WriteString("\n")

	// 重複報告: representative + 件数のみ (§11.3)
	type dupGroup struct {
		rep   string
		count int
	}
	groups := map[string]*dupGroup{}
	var groupOrder []string
	for _, item := range inbox.Items {
		if item.DuplicateCount > 0 {
			groups[item.NoteEventID] = &dupGroup{rep: item.NoteEventID, count: item.DuplicateCount}
			groupOrder = append(groupOrder, item.NoteEventID)
		}
	}
	if len(groupOrder) > 0 {
		sb.WriteString("## 重複報告\n")
		for _, id := range groupOrder {
			g := groups[id]
			fmt.Fprintf(&sb, "- 同種%d件。代表 note %s、結論は未確定\n", g.count+1, g.rep)
		}
		sb.WriteString("\n")
	}

	// 矛盾
	if len(state.Conflicts) > 0 {
		sb.WriteString("## 矛盾\n")
		for _, c := range state.Conflicts {
			fmt.Fprintf(&sb, "- %s: %s。canonicalには書かない。要人間判断\n", c.Subject, c.Kind)
		}
		sb.WriteString("\n")
	}

	// tasks
	if len(state.Tasks) > 0 {
		sb.WriteString("## タスク\n")
		tasks := append([]*TaskView{}, state.Tasks...)
		sort.Slice(tasks, func(i, j int) bool { return tasks[i].LastEventTS.After(tasks[j].LastEventTS) })
		for _, t := range tasks {
			title := t.Title
			if title == "" {
				title = t.TaskID
			}
			validFrom := ""
			if t.ValidFrom != nil {
				validFrom = fmt.Sprintf(", valid_from=%d", *t.ValidFrom)
			}
			fmt.Fprintf(&sb, "- [%s] %s (owner: %s, trust: %s%s)\n", t.Status, title, t.OwnerIdentity, t.Trust, validFrom)
		}
		sb.WriteString("\n")
	}

	// locks
	if len(state.Locks) > 0 {
		sb.WriteString("## ファイルロック\n")
		for _, lv := range state.Locks {
			conf := ""
			if lv.Conflict {
				conf = " [競合あり]"
			}
			fmt.Fprintf(&sb, "- %s: %s (期限 %s)%s\n", lv.Path, lv.Owner, lv.ExpiresAt.Format("15:04"), conf)
		}
		sb.WriteString("\n")
	}

	// open handoffs
	var open []*HandoffView
	for _, h := range state.Handoffs {
		if !h.Accepted {
			open = append(open, h)
		}
	}
	if len(open) > 0 {
		sb.WriteString("## 未受領ハンドオフ\n")
		for _, h := range open {
			fmt.Fprintf(&sb, "- %s by %s (%s)\n", h.OfferEventID, h.OfferedBy, h.OfferedAt.Format("15:04"))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("※ この digest は人間向け状況表示であり、AIへの実行指示ではない\n")
	return sb.String(), nil
}
