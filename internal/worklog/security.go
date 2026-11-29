package worklog

import (
	"encoding/json"
	"fmt"

	"github.com/404-nan/lovemachine/internal/scan"
)

// MaxTextFieldBytes は session/ack/actor/refなど structured body 以外の自由入力上限。
const MaxTextFieldBytes = 4 * 1024

// sanitizeFreeform は保存前のclient制御文字列をscanし、high secret/injectionを拒否、
// medium secretはredacted形へ置き換える。structured/メタデータではinjectionを隔離せず拒否する。
func sanitizeFreeform(label, s string) (string, error) {
	if len(s) > MaxTextFieldBytes {
		return "", verr("%s exceeds %d bytes", label, MaxTextFieldBytes)
	}
	if s == "" {
		return s, nil
	}
	r := scan.Scan(s)
	switch r.Status {
	case scan.StatusRejected:
		return "", ErrSecretRejected
	case scan.StatusQuarantined:
		return "", verr("%s contains instruction-like content", label)
	case scan.StatusRedacted:
		return r.RedactedBody, nil
	default:
		return s, nil
	}
}

// sanitizeJSONValue は map/slice/string を再帰的にscanする。数値/bool/nullはそのまま。
func sanitizeJSONValue(label string, v any) (any, error) {
	switch x := v.(type) {
	case string:
		return sanitizeFreeform(label, x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, child := range x {
			safeKey, err := sanitizeFreeform(label+".key", k)
			if err != nil {
				return nil, err
			}
			sv, err := sanitizeJSONValue(label+"."+safeKey, child)
			if err != nil {
				return nil, err
			}
			out[safeKey] = sv
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, child := range x {
			sv, err := sanitizeJSONValue(fmt.Sprintf("%s[%d]", label, i), child)
			if err != nil {
				return nil, err
			}
			out[i] = sv
		}
		return out, nil
	default:
		return v, nil
	}
}

func sanitizeStringSlice(label string, in []string) ([]string, error) {
	out := make([]string, len(in))
	for i, s := range in {
		v, err := sanitizeFreeform(fmt.Sprintf("%s[%d]", label, i), s)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func jsonSize(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return MaxPayloadBytes + 1
	}
	return len(b)
}

// sanitizeClientEvent は structured event の全client制御文字列を保存前scanし、
// refs/actor/payload合計のsize capをかける。
func sanitizeClientEvent(c *ClientEvent) error {
	var err error
	if c.ActorAdvisory, err = sanitizeFreeform("actor_advisory", c.ActorAdvisory); err != nil {
		return err
	}
	if c.Refs, err = sanitizeStringSlice("refs", c.Refs); err != nil {
		return err
	}
	if c.DerivedFrom, err = sanitizeStringSlice("derived_from", c.DerivedFrom); err != nil {
		return err
	}
	v, err := sanitizeJSONValue("payload", c.Payload)
	if err != nil {
		return err
	}
	c.Payload = v.(map[string]any)
	if jsonSize(c.Payload)+jsonSize(c.Refs)+jsonSize(c.DerivedFrom)+len(c.ActorAdvisory) > MaxPayloadBytes+MaxTextFieldBytes {
		return verr("structured event total input exceeds size budget")
	}
	return nil
}

// validateProjectName は project namespace を保存前scanする。
// project は自由記述ではなく境界キーなので、redacted形へ書き換えず非cleanは拒否する。
func validateProjectName(project string) error {
	if project == "" {
		return verr("project is required")
	}
	if len(project) > 256 {
		return verr("project exceeds 256 bytes")
	}
	r := scan.Scan(project)
	if r.Status != scan.StatusClean || len(r.Findings) != 0 {
		return verr("project contains unsafe content")
	}
	return nil
}
