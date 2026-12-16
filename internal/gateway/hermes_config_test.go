package gateway

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeHermesValue = "FAKE-hermes-worker-key-not-a-secret-000000"

func hermesConfig(t *testing.T, listen, hermes string) string {
	t.Helper()
	body := `{"state_dir": "` + filepath.Join(t.TempDir(), "state") + `", "gateway": {"listen": "` + listen + `", "hermes_token": "` + hermes + `"}}`
	p := filepath.Join(t.TempDir(), "love.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// gateway.hermes_token の env 参照は gateway serve の起動側だけが検証・解決する。
func TestResolveHermesTokenEnvReferenceOnly(t *testing.T) {
	t.Setenv("LOVE_TEST_HERMES", fakeHermesValue)
	if v, err := resolveHermesToken("env:LOVE_TEST_HERMES"); err != nil || v != fakeHermesValue {
		t.Fatalf("env reference: %v %q", err, v)
	}
	if v, err := resolveHermesToken(""); err != nil || v != "" {
		t.Fatalf("omitted: %v %q", err, v)
	}
	t.Setenv("LOVE_TEST_HERMES_EMPTY", "")
	t.Setenv("LOVE_TEST_HERMES_BLANK", " \n")
	os.Unsetenv("LOVE_TEST_HERMES_UNSET")
	for _, bad := range []string{
		fakeHermesValue, "env:", " env:LOVE_TEST_HERMES", "env: LOVE_TEST_HERMES", "env:LOVE_TEST_HERMES ",
		"env:LOVE_TEST_HERMES_EMPTY", "env:LOVE_TEST_HERMES_BLANK", "env:LOVE_TEST_HERMES_UNSET",
	} {
		v, err := resolveHermesToken(bad)
		if err == nil || v != "" {
			t.Errorf("hermes_token %q accepted (%q)", bad, v)
		} else if strings.Contains(err.Error(), "not-a-secret") {
			t.Errorf("error echoes the value: %v", err)
		}
	}
}

// 起動経路でも拒否される。拒否は loopback や State の検査より前で、鍵の値は出さない。
func TestServeRefusesBadHermesTokenReference(t *testing.T) {
	t.Setenv("LOVE_TEST_HERMES_EMPTY", "")
	os.Unsetenv("LOVE_TEST_HERMES_UNSET")
	t.Setenv("LOVE_TEST_HERMES", fakeHermesValue)
	for name, ref := range map[string]string{
		"literal": fakeHermesValue, "bare prefix": "env:", "empty": "env:LOVE_TEST_HERMES_EMPTY", "unset": "env:LOVE_TEST_HERMES_UNSET",
	} {
		var stderr bytes.Buffer
		if code := runServe([]string{"--config", hermesConfig(t, "127.0.0.1:0", ref)}, &stderr); code != 1 {
			t.Errorf("%s: exit %d, want 1", name, code)
		}
		if !strings.Contains(stderr.String(), "gateway.hermes_token") || strings.Contains(stderr.String(), "not-a-secret") {
			t.Errorf("%s: stderr = %q", name, stderr.String())
		}
	}
	// 正しい参照は解決を通り抜け、次の検査（非 loopback の listen）で止まる。サーバーは立てない。
	var stderr bytes.Buffer
	if code := runServe([]string{"--config", hermesConfig(t, "0.0.0.0:1", "env:LOVE_TEST_HERMES")}, &stderr); code != 1 || strings.Contains(stderr.String(), "hermes_token") {
		t.Errorf("valid reference: exit %d, stderr %q", code, stderr.String())
	}
}
