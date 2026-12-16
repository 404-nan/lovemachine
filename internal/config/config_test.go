package config

import (
	"os"
	"path/filepath"
	"strings"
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

func hermesJSON(v string) string {
	return `{"state_dir": "/tmp/s", "gateway": {"listen": "127.0.0.1:8420", "hermes_token": "` + v + `"}}`
}

func TestHermesTokenEnvReferenceOnly(t *testing.T) {
	t.Setenv("LOVE_TEST_HERMES", "FAKE-hermes-worker-key-not-a-secret-000000")
	c, err := Load(writeTemp(t, hermesJSON("env:LOVE_TEST_HERMES")))
	if err != nil || c.Gateway.HermesToken != "FAKE-hermes-worker-key-not-a-secret-000000" {
		t.Fatalf("env reference: %v %q", err, c.Gateway.HermesToken)
	}
	for _, bad := range []string{"FAKE-hermes-worker-key-not-a-secret-000000", "env:", " env:LOVE_TEST_HERMES"} {
		if _, err := Load(writeTemp(t, hermesJSON(bad))); err == nil {
			t.Errorf("hermes_token %q accepted", bad)
		} else if strings.Contains(err.Error(), "not-a-secret") {
			t.Errorf("error echoes the value: %v", err)
		}
	}
	t.Setenv("LOVE_TEST_HERMES_EMPTY", "")
	if _, err := Load(writeTemp(t, hermesJSON("env:LOVE_TEST_HERMES_EMPTY"))); err == nil {
		t.Error("empty env value accepted")
	}
	os.Unsetenv("LOVE_TEST_HERMES_UNSET")
	if _, err := Load(writeTemp(t, hermesJSON("env:LOVE_TEST_HERMES_UNSET"))); err == nil {
		t.Error("unset env accepted")
	}
	// 省略は今までどおり
	if c, err := Load(writeTemp(t, `{"state_dir": "/tmp/s", "gateway": {"listen": "x"}}`)); err != nil || c.Gateway.HermesToken != "" {
		t.Errorf("omitted: %v", err)
	}
}
