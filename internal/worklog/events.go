package worklog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// type/kind 対応表。spec §2.1 と v3 §6 の structured event 一覧の統合。
// kind は DB CHECK 制約の8種に限定される。
var typeKindMatrix = map[string]string{
	"note.captured":    "note",
	"inbox.captured":   "inbox",
	"note.structured":  "observation",
	"session.ended":    "observation",
	"task.started":     "progress",
	"task.progress":    "progress",
	"task.blocked":     "blocker",
	"task.unblocked":   "progress",
	"task.completed":   "progress",
	"task.reviewed":    "progress",
	"file.claimed":     "observation",
	"file.released":    "observation",
	"file.heartbeat":   "observation",
	"handoff.offered":  "handoff",
	"handoff.accepted": "handoff",
	"event.superseded": "supersede",
	"event.redacted":   "redact",
}

// completionTypes は evidence 必須の完了系 type。
var completionTypes = map[string]bool{
	"task.completed": true,
	"task.reviewed":  true,
}

// forbiddenPayloadKeys は injection 対策で structured payload に入れさせないキー (§10.3)。
var forbiddenPayloadKeys = map[string]bool{
	"instructions":  true,
	"commands":      true,
	"next_commands": true,
}

// ErrValidation は client 入力の検証失敗。
var ErrValidation = errors.New("worklog: validation error")

func verr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrValidation, fmt.Sprintf(format, args...))
}

// ClientEvent は client が送ってよい envelope の形。
// server 付与項目 (event_id/seq/ts/identity/session_id/prev_hash/hash/
// trust_tier/tainted) は schema 上は known だが値は常に無視・上書きする (§6.1)。top-level valid_to は拒否する。
// 特に trust_tier/tainted は provenance なので client 申告を一切信用しない。
type ClientEvent struct {
	// server-assigned: 無視されるが unknown field reject と両立させるため定義だけ存在
	EventID   any `json:"event_id,omitempty"`
	Seq       any `json:"seq,omitempty"`
	Ts        any `json:"ts,omitempty"`
	Identity  any `json:"identity,omitempty"`
	SessionID any `json:"session_id,omitempty"`
	PrevHash  any `json:"prev_hash,omitempty"`
	Hash      any `json:"hash,omitempty"`
	TrustTier any `json:"trust_tier,omitempty"`
	Tainted   any `json:"tainted,omitempty"`
	ValidTo   any `json:"valid_to,omitempty"`

	// ValidFrom は fact が世界で真になった時刻の advisory 申告。unix 秒。
	// ts (server write 時刻) とは別物で、payload に近い意味情報として client が
	// 知りうるため受理する。1日より先の未来は server が reject する。
	ValidFrom     *int64         `json:"valid_from,omitempty"`
	ActorAdvisory string         `json:"actor_advisory,omitempty"`
	Type          string         `json:"type"`
	Kind          string         `json:"kind,omitempty"`
	Payload       map[string]any `json:"payload"`
	Refs          []string       `json:"refs,omitempty"`
	DerivedFrom   []string       `json:"derived_from,omitempty"`
	Supersedes    string         `json:"supersedes,omitempty"`
	Redacts       string         `json:"redacts,omitempty"`
}

// DecodeClientEvent は client 生 JSON を strict decode する。unknown field は reject。
func DecodeClientEvent(raw []byte) (*ClientEvent, error) {
	var present map[string]json.RawMessage
	if err := json.Unmarshal(raw, &present); err == nil {
		if _, ok := present["valid_to"]; ok {
			return nil, verr("top-level valid_to is server/projection-derived and must not be supplied")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var ce ClientEvent
	if err := dec.Decode(&ce); err != nil {
		return nil, verr("invalid event json: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return nil, verr("invalid event json: trailing data")
	} else if !errors.Is(err, io.EOF) {
		return nil, verr("invalid event json: trailing data")
	}
	return &ce, nil
}

// validateTypeKind は type/kind の allowlist と整合を検査し、正規 kind を返す。
// kind 未指定なら matrix から補う。不一致は reject。
func validateTypeKind(typ, kind string) (string, error) {
	want, ok := typeKindMatrix[typ]
	if !ok {
		return "", verr("unknown type %q", typ)
	}
	if kind == "" {
		return want, nil
	}
	if kind != want {
		return "", verr("type %q requires kind %q, got %q", typ, want, kind)
	}
	return kind, nil
}

// validateScope は kind が scope に許されるか検査する。
// agent は decision/correction/redact を書けない (decision/correction は kind 空間に無いので
// type レベルで既に reject されるが、redact は明示的に拒否する)。
func validateScope(scope Scope, kind string) error {
	if !scope.valid() {
		return verr("invalid scope %q", scope)
	}
	switch kind {
	case "redact":
		if !scope.isHumanish() {
			return verr("kind redact requires admin/human scope")
		}
	case "note", "inbox", "observation", "progress", "blocker", "handoff", "supersede":
	default:
		return verr("unknown kind %q", kind)
	}
	return nil
}

// scanForbiddenKeys は payload を再帰的に調べ命令系キーを reject する。
func scanForbiddenKeys(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	for k, val := range m {
		if forbiddenPayloadKeys[k] {
			return verr("payload key %q is forbidden (instruction-like freeform)", k)
		}
		switch child := val.(type) {
		case map[string]any:
			if err := scanForbiddenKeys(child); err != nil {
				return err
			}
		case []any:
			for _, item := range child {
				if err := scanForbiddenKeys(item); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// validateStructuredPayload は structured event 共通の payload 検査。
func validateStructuredPayload(typ string, payload map[string]any) error {
	if payload == nil {
		return verr("payload is required")
	}
	if err := scanForbiddenKeys(payload); err != nil {
		return err
	}
	b, err := canonicalPayload(payload)
	if err != nil {
		return verr("payload not serializable: %v", err)
	}
	if len(b) > MaxPayloadBytes {
		return verr("payload exceeds %d bytes", MaxPayloadBytes)
	}
	if completionTypes[typ] {
		ev, _ := payload["evidence"].(string)
		if ev == "" {
			return verr("type %q requires non-empty evidence", typ)
		}
	}
	if typ == "task.reviewed" {
		if payloadStr(payload, "verdict") != "pass" && payloadStr(payload, "verdict") != "fail" {
			return verr("task.reviewed requires verdict pass|fail")
		}
		if payloadStr(payload, "verification_level") == "" {
			return verr("task.reviewed requires verification_level")
		}
	}
	if typ == "task.started" || typ == "task.progress" || typ == "task.blocked" || typ == "task.unblocked" || typ == "task.completed" || typ == "task.reviewed" {
		if payloadStr(payload, "task_id") == "" {
			return verr("type %q requires payload.task_id", typ)
		}
	}
	if typ == "task.progress" {
		if payloadStr(payload, "summary") == "" {
			return verr("task.progress requires payload.summary")
		}
		if c := payloadStr(payload, "confidence"); c != "" && c != "low" && c != "medium" && c != "high" {
			return verr("confidence must be low|medium|high")
		}
	}
	if err := validateRoutingMetadata(payload); err != nil {
		return err
	}
	return nil
}

// payloadStr は payload から文字列を取り出す helper。
func payloadStr(p map[string]any, key string) string {
	s, _ := p[key].(string)
	return s
}

// payloadBool は payload から bool を取り出す helper。
func payloadBool(p map[string]any, key string) bool {
	b, _ := p[key].(bool)
	return b
}

// validateRoutingMetadata は intake §6 の任意routing metadataを、指定時だけenum検査する。
func validateRoutingMetadata(p map[string]any) error {
	enums := map[string]map[string]bool{
		"role":           {"development": true, "review": true, "research": true, "design": true, "operations": true, "documentation": true, "command": true},
		"priority":       {"low": true, "medium": true, "high": true, "urgent": true},
		"intake_kind":    {"instruction": true, "request": true, "idea": true, "issue": true, "incident": true, "question": true},
		"source":         {"owner": true, "system": true, "worker": true, "external": true, "user": true},
		"source_channel": {"mcp": true, "cli": true, "discord": true, "pwa": true, "github": true, "web": true},
		"risk_tier":      {"R0": true, "R1": true, "R2": true, "R3": true},
		"approval_state": {"none": true, "pending": true, "approved": true, "rejected": true},
	}
	for key, allowed := range enums {
		v, ok := p[key]
		if !ok || v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok || !allowed[s] {
			return verr("routing metadata %s has invalid value %v", key, v)
		}
	}
	return nil
}
