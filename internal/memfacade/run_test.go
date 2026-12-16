package memfacade

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Gateway だけが使う gateway.hermes_token が、memory-facade の起動を止めてはならない。
// 鍵は Gateway の環境にだけ置くので、memory-facade 側では参照先の環境変数が無いのが普通。
func TestRunIgnoresGatewayOnlyHermesTokenReference(t *testing.T) {
	// loopback の port を先に塞いでおく。設定・token・projection の検査を全部通ったあと、
	// 最後の listen で必ず止まるので、サーバーを立てずに「そこまで進んだ」ことを確かめられる。
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	proj := writeProjection(t, happySections())
	t.Setenv("LOVE_TEST_FACADE_TOKEN", "FAKE-facade-token-not-a-secret")
	if _, ok := os.LookupEnv("LOVE_TEST_HERMES_ONLY_ON_GATEWAY"); ok {
		t.Fatal("test variable must be unset")
	}
	for name, hermes := range map[string]string{
		"unset env reference": `"env:LOVE_TEST_HERMES_ONLY_ON_GATEWAY"`,
		"omitted":             "",
	} {
		hermesField := ""
		if hermes != "" {
			hermesField = `, "hermes_token": ` + hermes
		}
		cfg := `{"gateway": {"listen": "127.0.0.1:0"` + hermesField + `},
  "memory_facade": {"listen": "` + busy.Addr().String() + `", "token": "env:LOVE_TEST_FACADE_TOKEN", "projection_path": "` + proj + `"}}`
		path := filepath.Join(t.TempDir(), "love.json")
		if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		if code := Run([]string{"--config", path}, &stderr); code != 1 {
			t.Fatalf("%s: exit %d, want 1 (busy port)", name, code)
		}
		if !strings.Contains(stderr.String(), "memory-facade: listen:") || strings.Contains(stderr.String(), "environment variable") {
			t.Errorf("%s: startup stopped before listen: %q", name, stderr.String())
		}
	}
}
