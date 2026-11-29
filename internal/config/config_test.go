package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTemp(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "love.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const validJSON = `{
  "state_dir": "/tmp/love-state",
  "gateway": {"listen": "127.0.0.1:8420", "admin_listen": "127.0.0.1:8422"},
  "memory_facade": {"listen": "127.0.0.1:8421", "token": "env:LOVE_TEST_TOKEN", "projection_path": "/tmp/projection.json"}
}`

func TestLoadValid(t *testing.T) {
	t.Setenv("LOVE_TEST_TOKEN", "token-from-env")
	c, err := Load(writeTemp(t, validJSON))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.MemoryFacade.Token != "token-from-env" {
		t.Errorf("token = %q, want env value", c.MemoryFacade.Token)
	}
	if c.Gateway.Listen != "127.0.0.1:8420" {
		t.Errorf("listen = %q", c.Gateway.Listen)
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	t.Setenv("LOVE_TEST_TOKEN", "x")
	body := validJSON[:len(validJSON)-2] + `, "typo_field": 1}`
	if _, err := Load(writeTemp(t, body)); err == nil {
		t.Fatal("expected error for unknown field")
	}
}

func TestUnsetEnvRejected(t *testing.T) {
	os.Unsetenv("LOVE_TEST_TOKEN")
	if _, err := Load(writeTemp(t, validJSON)); err == nil {
		t.Fatal("expected error for unset env var")
	}
}

func TestLiteralSecretRejected(t *testing.T) {
	body := `{
	  "state_dir": "/tmp/love-state",
	  "gateway": {"listen": "x", "admin_listen": "y"},
	  "memory_facade": {"listen": "z", "token": "sk-fake0000000000000000000000000000", "projection_path": "/tmp/p.json"}
	}`
	if _, err := Load(writeTemp(t, body)); err == nil {
		t.Fatal("expected error for literal secret in config")
	}
}

func TestEnvExpandedSecretAccepted(t *testing.T) {
	// env 経由で来た秘密は正当。ファイル内平文だけを拒否する設計
	t.Setenv("LOVE_TEST_TOKEN", "sk-fake0000000000000000000000000000")
	c, err := Load(writeTemp(t, validJSON))
	if err != nil {
		t.Fatalf("env-sourced secret should be accepted: %v", err)
	}
	if c.MemoryFacade.Token != "sk-fake0000000000000000000000000000" {
		t.Error("token not expanded")
	}
}
