// Package mcpconfig syncs a local MCP server entry into common AI client config files.
package mcpconfig

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/404-nan/lovemachine/internal/gitsafety"
)

const (
	managedBegin = "# BEGIN lovemachine managed MCP servers"
	managedEnd   = "# END lovemachine managed MCP servers"
)

type ServerSpec struct {
	Name    string
	Command string
	Args    []string
}

var serverNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func validate(spec ServerSpec) error {
	if !serverNameRE.MatchString(spec.Name) {
		return fmt.Errorf("bad MCP server name %q", spec.Name)
	}
	if strings.TrimSpace(spec.Command) == "" || strings.ContainsAny(spec.Command, "\r\n") {
		return errors.New("MCP command must be one non-empty line")
	}
	for _, arg := range spec.Args {
		if strings.ContainsAny(arg, "\r\n") {
			return errors.New("MCP args must not contain newlines")
		}
	}
	return nil
}

func atomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lovemachine-mcpconfig-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmpName, 0o600)
	return os.Rename(tmpName, path)
}

// writeFile replaces path with data. orig is what the caller read (nil when
// the file did not exist); if the file no longer matches it, nothing is
// written, so an edit made by the user or the client meanwhile is not lost.
func writeFile(path string, orig, data []byte, dry bool) (string, error) {
	if dry {
		return "would write " + path, nil
	}
	if beforeWriteHook != nil {
		beforeWriteHook(path)
	}
	now, err := os.ReadFile(path)
	switch {
	case os.IsNotExist(err):
		now = nil
	case err != nil:
		return "", err
	}
	if (now == nil) != (orig == nil) || !bytes.Equal(now, orig) {
		return "", fmt.Errorf("%s changed while syncing; left unchanged, run sync-mcp again", path)
	}
	if orig != nil {
		backup := path + ".bak-lovemachine"
		if _, err := os.Stat(backup); os.IsNotExist(err) {
			if err := os.WriteFile(backup, orig, 0o600); err != nil {
				return "", err
			}
		}
	}
	if err := atomicWrite(path, data); err != nil {
		return "", err
	}
	return "wrote " + path, nil
}

// errTrailing marks a file with text after its JSON object (usually a
// comment). Rewriting it would silently drop that text, so it is skipped.
var errTrailing = errors.New("text after the JSON object")

// readJSONObject parses path as one JSON object. raw is the file content, or
// nil when the file does not exist.
func readJSONObject(path string) (data map[string]any, raw []byte, err error) {
	raw, err = os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]any{}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	data = map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return data, raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep large integers exactly as written
	if err := dec.Decode(&data); err != nil {
		return nil, raw, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	if len(bytes.TrimSpace(raw[dec.InputOffset():])) > 0 {
		return nil, raw, errTrailing
	}
	return data, raw, nil
}

// skipped is returned by a writer that left a config alone on purpose
// (writing would lose something the user wrote). Sync reports it as a
// "skip" line, not as an error, but it does not count as synced.
type skipped struct{ msg string }

func (s skipped) Error() string { return s.msg }

func skipTrailing(path string) error {
	return skipped{"skip " + path + ": has text after the JSON object (a comment?), which a rewrite would drop; left unchanged"}
}

func encodeJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// objectAt returns data[key] as an object, creating it when absent. A value
// of another type is an error: we never replace what we do not understand.
func objectAt(data map[string]any, key, path string) (map[string]any, error) {
	v, ok := data[key]
	if !ok || v == nil {
		m := map[string]any{}
		data[key] = m
		return m, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: %q is not an object; left unchanged", path, key)
	}
	return m, nil
}

// upsert sets the managed keys of servers[name] and keeps every other key the
// user added (env, disabled, autoApprove, timeouts...) unless drop says so.
// It reports whether anything changed.
func upsert(servers map[string]any, name string, managed map[string]any, drop func(key string, v any) bool, path string) (bool, error) {
	old, exists := servers[name]
	entry := map[string]any{}
	if exists {
		m, ok := old.(map[string]any)
		if !ok {
			return false, fmt.Errorf("%s: server %q is not an object; left unchanged", path, name)
		}
		for k, v := range m {
			if drop == nil || !drop(k, v) {
				entry[k] = v
			}
		}
	}
	for k, v := range managed {
		entry[k] = v
	}
	if exists && sameJSON(old, entry) {
		return false, nil
	}
	servers[name] = entry
	return true, nil
}

// remoteKeys belong to HTTP/SSE entries in the mcpServers format used by
// Claude Code, Gemini, Kiro, Cursor, Windsurf, Qwen, Devin and Amazon Q.
// They are dropped when the entry becomes a stdio one, so it never carries
// both a command and a url.
var remoteKeys = map[string]bool{
	"url": true, "httpUrl": true, "serverUrl": true, "headers": true,
	"oauth": true, "authProviderType": true, "transport": true,
}

func mergeJSON(path string, spec ServerSpec, dry bool) (string, error) {
	data, orig, err := readJSONObject(path)
	if errors.Is(err, errTrailing) {
		return "", skipTrailing(path)
	}
	if err != nil {
		return "", err
	}
	servers, err := objectAt(data, "mcpServers", path)
	if err != nil {
		return "", err
	}
	managed := map[string]any{"command": spec.Command}
	if len(spec.Args) > 0 {
		managed["args"] = spec.Args
	}
	drop := func(k string, v any) bool {
		return remoteKeys[k] || (k == "args" && len(spec.Args) == 0) || (k == "type" && v != "stdio")
	}
	changed, err := upsert(servers, spec.Name, managed, drop, path)
	if err != nil {
		return "", err
	}
	if !changed {
		return "unchanged " + path, nil
	}
	raw, err := encodeJSON(data)
	if err != nil {
		return "", err
	}
	return writeFile(path, orig, raw, dry)
}

// openCodeLocalKeys are the keys OpenCode's schema allows on a local server
// (additionalProperties is false), in the current mcp.servers layout and in
// the older layout directly under mcp. Everything else, such as url, headers
// and oauth left from a remote entry, is dropped.
var openCodeLocalKeys = map[bool]map[string]bool{
	false: {"type": true, "command": true, "cwd": true, "environment": true, "disabled": true, "codemode": true, "timeout": true, "protocol": true, "pool": true},
	true:  {"type": true, "command": true, "cwd": true, "environment": true, "enabled": true, "timeout": true},
}

// writeOpenCode writes {"mcp":{"servers":{name:{"type":"local","command":[...]}}}}.
// A server already listed in the older layout (directly under "mcp") is
// updated there instead, so the name never appears twice. A .jsonc file is
// edited only when it holds plain JSON; comments would be lost otherwise.
func writeOpenCode(path string, spec ServerSpec, dry bool) (string, error) {
	data, orig, err := readJSONObject(path)
	if errors.Is(err, errTrailing) {
		return "", skipTrailing(path)
	}
	if err != nil {
		if strings.HasSuffix(path, ".jsonc") {
			return "", skipped{fmt.Sprintf("skip %s: has comments or trailing commas, so it is not rewritten; add the server with: opencode mcp add %s --global -- %s", path, spec.Name, strings.Join(append([]string{spec.Command}, spec.Args...), " "))}
		}
		return "", err
	}
	mcp, err := objectAt(data, "mcp", path)
	if err != nil {
		return "", err
	}
	servers := mcp
	_, legacy := mcp[spec.Name]
	legacy = legacy && spec.Name != "servers" && spec.Name != "timeout"
	if !legacy {
		if servers, err = objectAt(mcp, "servers", path); err != nil {
			return "", err
		}
	}
	command := append([]string{spec.Command}, spec.Args...)
	allowed := openCodeLocalKeys[legacy]
	drop := func(k string, _ any) bool { return !allowed[k] }
	changed, err := upsert(servers, spec.Name, map[string]any{"type": "local", "command": command}, drop, path)
	if err != nil {
		return "", err
	}
	if !changed {
		return "unchanged " + path, nil
	}
	if _, ok := data["$schema"]; !ok {
		data["$schema"] = "https://opencode.ai/config.json"
	}
	raw, err := encodeJSON(data)
	if err != nil {
		return "", err
	}
	return writeFile(path, orig, raw, dry)
}

func quoteTOML(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

var bareTOMLKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// tomlKey writes a server name as a TOML key: bare when allowed, otherwise
// quoted, so "foo.bar" stays one name instead of a nested table.
func tomlKey(name string) string {
	if bareTOMLKey.MatchString(name) {
		return name
	}
	return quoteTOML(name)
}

func codexBlock(spec ServerSpec) string {
	var b strings.Builder
	b.WriteString(managedBegin + "\n")
	b.WriteString("[mcp_servers." + tomlKey(spec.Name) + "]\n")
	b.WriteString("command = " + quoteTOML(spec.Command) + "\n")
	if len(spec.Args) > 0 {
		quoted := make([]string, len(spec.Args))
		for i, arg := range spec.Args {
			quoted[i] = quoteTOML(arg)
		}
		b.WriteString("args = [" + strings.Join(quoted, ", ") + "]\n")
	}
	b.WriteString(managedEnd + "\n")
	return b.String()
}

func writeCodex(path string, spec ServerSpec, dry bool) (string, error) {
	old := ""
	var orig []byte
	if raw, err := os.ReadFile(path); err == nil {
		old, orig = string(raw), raw
	} else if !os.IsNotExist(err) {
		return "", err
	}
	block := codexBlock(spec)
	var next, outside string
	if strings.Contains(old, managedBegin) && strings.Contains(old, managedEnd) {
		before := strings.SplitN(old, managedBegin, 2)[0]
		afterParts := strings.SplitN(old, managedEnd, 2)
		after := ""
		if len(afterParts) == 2 {
			after = afterParts[1]
		}
		outside = before + after
		next = strings.TrimRight(before, "\n")
		if next != "" {
			next += "\n\n"
		}
		next += block
		if strings.TrimSpace(after) != "" {
			next += "\n" + strings.TrimLeft(after, "\n")
		}
	} else {
		outside = old
		next = strings.TrimRight(old, "\n")
		if strings.TrimSpace(next) != "" {
			next += "\n\n"
		}
		next += block
	}
	// A table the user wrote by hand would be defined twice (invalid TOML).
	names := `"` + regexp.QuoteMeta(spec.Name) + `"|'` + regexp.QuoteMeta(spec.Name) + `'`
	if bareTOMLKey.MatchString(spec.Name) {
		names += `|` + regexp.QuoteMeta(spec.Name)
	}
	table := regexp.MustCompile(`(?m)^\s*\[\s*mcp_servers\s*\.\s*(` + names + `)\s*\]`)
	if table.MatchString(outside) {
		return "", skipped{fmt.Sprintf("skip %s: [mcp_servers.%s] is already defined outside the managed block; left unchanged", path, spec.Name)}
	}
	if next == old {
		return "unchanged " + path, nil
	}
	return writeFile(path, orig, []byte(next), dry)
}

// Client names accepted by Options.Only.
const (
	ClientClaude   = "claude"
	ClientCodex    = "codex"
	ClientGemini   = "gemini"
	ClientDevin    = "devin"
	ClientKiro     = "kiro"
	ClientOpenCode = "opencode"
	ClientQwen     = "qwen"
	ClientCursor   = "cursor"
	ClientWindsurf = "windsurf"
	ClientAmazonQ  = "amazonq"
)

type target struct {
	client string
	path   string
	// dir must exist for the client to count as installed; "" means always
	// write (the original four clients keep their old behavior).
	dir   string
	write func(string, ServerSpec, bool) (string, error)
}

func targets(home string) []target {
	j := func(p ...string) string { return filepath.Join(append([]string{home}, p...)...) }
	opencode := j(".config", "opencode", "opencode.json")
	if _, err := os.Stat(j(".config", "opencode", "opencode.jsonc")); err == nil {
		if _, err := os.Stat(opencode); os.IsNotExist(err) {
			opencode = j(".config", "opencode", "opencode.jsonc")
		}
	}
	return []target{
		{ClientClaude, j(".claude.json"), "", mergeJSON},
		{ClientCodex, j(".codex", "config.toml"), "", writeCodex},
		{ClientGemini, j(".gemini", "settings.json"), "", mergeJSON},
		{ClientDevin, j(".config", "devin", "mcp_config.json"), "", mergeJSON},
		{ClientKiro, j(".kiro", "settings", "mcp.json"), j(".kiro"), mergeJSON},
		{ClientOpenCode, opencode, j(".config", "opencode"), writeOpenCode},
		{ClientQwen, j(".qwen", "settings.json"), j(".qwen"), mergeJSON},
		{ClientCursor, j(".cursor", "mcp.json"), j(".cursor"), mergeJSON},
		{ClientWindsurf, j(".codeium", "windsurf", "mcp_config.json"), j(".codeium", "windsurf"), mergeJSON},
		{ClientAmazonQ, j(".aws", "amazonq", "mcp.json"), j(".aws", "amazonq"), mergeJSON},
	}
}

// Clients lists every client name Sync knows, in sync order.
func Clients() []string {
	var out []string
	for _, t := range targets("") {
		out = append(out, t.client)
	}
	return out
}

// Options tune Sync.
type Options struct {
	DryRun bool
	// Only limits the sync to these client names (see Clients). Named
	// clients are written even when their config directory does not exist.
	Only []string
	// StateDir holds the per-file lock (default: <home>/.local/state/lovemachine).
	StateDir string
}

// lockTarget serializes read-modify-write of one config file across love
// processes. On platforms without file locks it returns a no-op release.
func lockTarget(stateDir, path string) (func(), error) {
	sum := sha256.Sum256([]byte(path))
	lock, err := gitsafety.AcquireLock(gitsafety.LockOptions{
		StateDir: stateDir, Name: "mcpconfig-" + hex.EncodeToString(sum[:])[:32], Mode: "exclusive", Timeout: 10 * time.Second,
		Owner: gitsafety.Owner{Task: "sync-mcp", AIKind: "lovemachine", Host: "localhost"},
	})
	if errors.Is(err, gitsafety.ErrLockUnsupported) {
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { _ = lock.Release() }, nil
}

// Sync writes the stdio server entry into every known client config. It
// fails (ErrNothingSynced) when no requested config was written or already
// up to date, for example when every one was skipped. The
// original four (Claude Code, Codex, Gemini, Devin) are always written; the
// others only when the client's config directory exists. Other servers and
// other keys are kept, an entry that is already right is not rewritten, and
// the first write of an existing file leaves a .bak-lovemachine copy. One
// broken file does not stop the rest; its error is returned at the end.
func Sync(home string, spec ServerSpec, opt Options) ([]string, error) {
	if home == "" {
		return nil, errors.New("home is empty")
	}
	if err := validate(spec); err != nil {
		return nil, err
	}
	only := map[string]bool{}
	known := map[string]bool{}
	for _, c := range Clients() {
		known[c] = true
	}
	for _, c := range opt.Only {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if !known[c] {
			return nil, fmt.Errorf("unknown client %q (known: %s)", c, strings.Join(Clients(), ", "))
		}
		only[c] = true
	}
	if opt.StateDir == "" {
		opt.StateDir = filepath.Join(home, ".local", "state", "lovemachine")
	}
	var actions []string
	var errs []error
	synced, skips := 0, 0
	for _, t := range targets(home) {
		if len(only) > 0 && !only[t.client] {
			continue
		}
		if len(only) == 0 && t.dir != "" {
			if info, err := os.Stat(t.dir); err != nil || !info.IsDir() {
				actions = append(actions, fmt.Sprintf("skip %s: %s not found (not installed)", t.client, t.dir))
				continue
			}
		}
		release := func() {}
		if !opt.DryRun {
			r, err := lockTarget(opt.StateDir, t.path)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", t.client, err))
				actions = append(actions, fmt.Sprintf("error %s: %v", t.path, err))
				continue
			}
			release = r
		}
		action, err := t.write(t.path, spec, opt.DryRun)
		release()
		var skip skipped
		if errors.As(err, &skip) {
			actions = append(actions, skip.msg)
			skips++
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.client, err))
			actions = append(actions, fmt.Sprintf("error %s: %v", t.path, err))
			continue
		}
		actions = append(actions, action)
		synced++
	}
	if synced == 0 {
		errs = append(errs, fmt.Errorf("%w (%d skipped, %d failed)", ErrNothingSynced, skips, len(errs)))
	}
	return actions, errors.Join(errs...)
}

// beforeWriteHook, when set (tests only), runs after a config is read and
// before it is replaced.
var beforeWriteHook func(path string)

// ErrNothingSynced is returned when no requested client config was written.
var ErrNothingSynced = errors.New("no client config was synced")
