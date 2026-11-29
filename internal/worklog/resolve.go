package worklog

import (
	"context"
	"database/sql"
	"sort"
)

// redactSpan は redact event payload の span。
type redactSpan struct {
	Start  int
	End    int
	Reason string
}

// supersedeIndex は event id → それを supersede する event の一覧（時系列順）。
// chain 解決は projection/digest で共通利用する。raw events は決して変更しない (§9)。
type supersedeIndex map[string][]*Event

func buildSupersedeIndex(events []*Event) supersedeIndex {
	idx := supersedeIndex{}
	for _, ev := range events {
		if ev.Type == "event.superseded" && ev.Supersedes != "" {
			idx[ev.Supersedes] = append(idx[ev.Supersedes], ev)
		}
	}
	return idx
}

// effectiveEvent は supersede chain を解決し、現在有効な event を返す。
// target を supersede する event があれば最新へ辿る（newest wins, §9）。
// 返り値の superseded は chain 途中で否定されたか。
func effectiveEvent(idx supersedeIndex, ev *Event) (effective *Event, superseded bool) {
	cur := ev
	seen := map[string]bool{ev.EventID: true}
	for {
		nexts := idx[cur.EventID]
		if len(nexts) == 0 {
			return cur, cur != ev
		}
		// 最新の supersede event へ（複数ある場合は seq が大きい方）
		sort.Slice(nexts, func(i, j int) bool { return nexts[i].Seq < nexts[j].Seq })
		next := nexts[len(nexts)-1]
		if seen[next.EventID] {
			// 循環はあり得ないが防御的に打ち切る
			return cur, cur != ev
		}
		seen[next.EventID] = true
		cur = next
	}
}

// applyEffectiveValidTo は読み出した event 列へ supersede 由来の valid_to を付ける。
// DB の正本行は変更せず、読み出し側のコピーだけを無効化済み表現にする。
// 同一 event を複数回 supersede した場合でも、fact が最初に無効化された時刻が
// valid_to になる。idx は seq 昇順の events から作られるので先頭が最初。
func applyEffectiveValidTo(events []*Event) {
	idx := buildSupersedeIndex(events)
	for _, ev := range events {
		if ev.ValidTo != nil {
			continue
		}
		nexts := idx[ev.EventID]
		if len(nexts) == 0 {
			continue
		}
		validTo := nexts[0].Ts
		ev.ValidTo = &validTo
	}
}

// ResolveEvent は event を supersede 解決つきで読む。
// 返す Event はコピーで、supersede 済みなら ValidTo に最初の supersede event の
// ts が入る。append-only の正本行へ valid_to を書き戻さないための投影層表現。
func (w *Worklog) ResolveEvent(ctx context.Context, eventID string) (*Event, bool, error) {
	events, err := w.loadEvents(ctx, "")
	if err != nil {
		return nil, false, err
	}
	idx := buildSupersedeIndex(events)
	for _, ev := range events {
		if ev.EventID != eventID {
			continue
		}
		resolved := *ev
		return &resolved, len(idx[ev.EventID]) > 0, nil
	}
	return nil, false, sql.ErrNoRows
}

// redactionInfo は event 単位の redact 適用結果。
type redactionInfo struct {
	WholeBody bool
	Spans     []redactSpan
	Version   int
}

// redactionIndex は target event id → redaction 合成結果。
func buildRedactionIndex(events []*Event) map[string]*redactionInfo {
	out := map[string]*redactionInfo{}
	for _, ev := range events {
		if ev.Type != "event.redacted" || ev.Redacts == "" {
			continue
		}
		ri := out[ev.Redacts]
		if ri == nil {
			ri = &redactionInfo{}
			out[ev.Redacts] = ri
		}
		ri.Version++
		if payloadBool(ev.Payload, "whole_body") {
			ri.WholeBody = true
		}
		if spans, ok := ev.Payload["spans"].([]any); ok {
			for _, s := range spans {
				m, ok := s.(map[string]any)
				if !ok {
					continue
				}
				start, _ := m["start"].(float64)
				end, _ := m["end"].(float64)
				reason, _ := m["reason"].(string)
				ri.Spans = append(ri.Spans, redactSpan{Start: int(start), End: int(end), Reason: reason})
			}
		}
	}
	// span は後ろ順適用のため start 昇順に揃える
	for _, ri := range out {
		sort.Slice(ri.Spans, func(i, j int) bool { return ri.Spans[i].Start < ri.Spans[j].Start })
	}
	return out
}

// applyRedactionText は body に redaction を適用した表示用文字列を返す。
// raw object は変更せず、表示層でのみ伏字にする (§8.2)。
func applyRedactionText(body string, ri *redactionInfo) string {
	if ri == nil {
		return body
	}
	if ri.WholeBody {
		return "[REDACTED:whole_body]"
	}
	out := body
	for i := len(ri.Spans) - 1; i >= 0; i-- {
		sp := ri.Spans[i]
		if sp.Start < 0 || sp.End > len(out) || sp.Start >= sp.End {
			continue
		}
		out = out[:sp.Start] + "[REDACTED:" + sp.Reason + "]" + out[sp.End:]
	}
	return out
}

// applyRedactionsToBody は event 単位の redact を DB から集めて body に適用する。
// redaction 行の lookup/parse に失敗したときは平文へ落ちず、本文全体を伏せる。
func (w *Worklog) applyRedactionsToBody(ctx context.Context, eventID, body string) (string, bool) {
	failClosed := func() (string, bool) {
		return "[REDACTED:redaction_lookup_failed]", true
	}
	rows, err := w.db.QueryContext(ctx,
		`SELECT payload_json FROM work_events WHERE type = 'event.redacted' AND redacts = ? ORDER BY seq ASC`,
		eventID)
	if err != nil {
		return failClosed()
	}
	defer rows.Close()
	var payloads []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return failClosed()
		}
		payloads = append(payloads, p)
	}
	if err := rows.Err(); err != nil {
		return failClosed()
	}
	if len(payloads) == 0 {
		return body, false
	}
	// payload から redactionInfo を直接組み立てる（全 event load は重いので SQL で絞った）
	var events []*Event
	for _, p := range payloads {
		m := map[string]any{}
		if err := jsonUnmarshalStr(p, &m); err != nil {
			return failClosed()
		}
		events = append(events, &Event{Type: "event.redacted", Redacts: eventID, Payload: m})
	}
	idx := buildRedactionIndex(events)
	ri := idx[eventID]
	if ri == nil {
		return failClosed()
	}
	return applyRedactionText(body, ri), true
}
