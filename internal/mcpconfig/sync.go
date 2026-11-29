// Package mcpconfig syncs a local MCP server entry into common AI client config files.
package mcpconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

func writeFile(path string, data []byte, dry bool) (string, error) {
	if dry {
		return "would write " + path, nil
	}
	if _, err := os.Stat(path); err == nil {
		backup := path + ".bak-lovemachine"
		if _, err := os.Stat(backup); os.IsNotExist(err) {
			raw, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			if err := os.WriteFile(backup, raw, 0o600); err != nil {
				return "", err
			}
		}
	}
	if err := atomicWrite(path, data); err != nil {
		return "", err
	}
	return "wrote " + path, nil
}

func mergeJSON(path string, spec ServerSpec, dry bool) (string, error) {
	data := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &data); err != nil {
			return "", fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	servers, _ := data["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	entry := map[string]any{"command": spec.Command}
	if len(spec.Args) > 0 {
		entry["args"] = spec.Args
	}
	servers[spec.Name] = entry
	data["mcpServers"] = servers
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return "", err
	}
	return writeFile(path, append(raw, '\n'), dry)
}

func quoteTOML(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func codexBlock(spec ServerSpec) string {
	var b strings.Builder
	b.WriteString(managedBegin + "\n")
	b.WriteString("[mcp_servers." + spec.Name + "]\n")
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
	if raw, err := os.ReadFile(path); err == nil {
		old = string(raw)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	block := codexBlock(spec)
	var next string
	if strings.Contains(old, managedBegin) && strings.Contains(old, managedEnd) {
		before := strings.SplitN(old, managedBegin, 2)[0]
		afterParts := strings.SplitN(old, managedEnd, 2)
		after := ""
		if len(afterParts) == 2 {
			after = afterParts[1]
		}
		next = strings.TrimRight(before, "\n") + "\n\n" + block
		if strings.TrimSpace(after) != "" {
			next += "\n" + strings.TrimLeft(after, "\n")
		}
	} else {
		next = strings.TrimRight(old, "\n")
		if strings.TrimSpace(next) != "" {
			next += "\n\n"
		}
		next += block
	}
	return writeFile(path, []byte(next), dry)
}

// Sync writes the stdio server entry for Claude Code, Codex, Gemini, and Devin CLI.
func Sync(home string, spec ServerSpec, dry bool) ([]string, error) {
	if home == "" {
		return nil, errors.New("home is empty")
	}
	if err := validate(spec); err != nil {
		return nil, err
	}
	targets := []struct {
		path  string
		write func(string, ServerSpec, bool) (string, error)
	}{
		{filepath.Join(home, ".claude.json"), mergeJSON},
		{filepath.Join(home, ".codex", "config.toml"), writeCodex},
		{filepath.Join(home, ".gemini", "settings.json"), mergeJSON},
		{filepath.Join(home, ".config", "devin", "mcp_config.json"), mergeJSON},
	}
	actions := make([]string, 0, len(targets))
	for _, target := range targets {
		action, err := target.write(target.path, spec, dry)
		if err != nil {
			return actions, err
		}
		actions = append(actions, action)
	}
	return actions, nil
}
