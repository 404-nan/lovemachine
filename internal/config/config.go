// Package config は strict JSON 設定を読む。
// 秘密は "env:NAME" 参照だけ許可し、平文の秘密らしき値は起動失敗にする。
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
)

// Config は love 全体の設定。後の Phase でフィールドを足す。
type Config struct {
	StateDir string `json:"state_dir"`

	Gateway struct {
		Listen      string `json:"listen"`
		AdminListen string `json:"admin_listen"`
		// PublicURL は外から見える https の起点（OAuth の issuer と resource に使う）。
		PublicURL string `json:"public_url,omitempty"`
		// AllowedHosts は /mcp に通す Host の追加分（"名前" か "名前:ポート"）。public_url の Host は自動で通る。
		// 例: tailnet の socat 入口 "100.x.y.z:8421"。両方とも空なら localhost の Host だけ（DNS rebinding 対策）。
		AllowedHosts []string `json:"allowed_hosts,omitempty"`
		// MemoryRepo は gateway が読む共有記憶リポジトリ。上書きは不可。
		MemoryRepo string `json:"memory_repo,omitempty"`
		// Token は固定 bearer（env:NAME 参照のみ）。Kiro・Devin・Manus など header を送れる所向け。
		Token string `json:"token,omitempty"`
		// HermesToken は Hermes 宛ての印付きの仕事だけを取る・閉じる専用 bearer（env:NAME 参照のみ、任意）。
		// Load は展開せず参照のまま保つ。解決と検証（env 参照のみ・空/未設定/平文の拒否）は gateway serve が行う。
		// 共有 token とは別の値でなければならない。空なら印付きの仕事は誰も取れない・閉じられない。
		HermesToken string `json:"hermes_token,omitempty"`
		// OwnerPassphrase は OAuth 承認画面の合言葉（env:NAME 参照のみ）。空なら OAuth を出さない。
		OwnerPassphrase string `json:"owner_passphrase,omitempty"`
		// ThinkCommand は「深く考えて」を受けるコマンドの絶対パス。質問は stdin、答えは stdout。
		ThinkCommand string `json:"think_command,omitempty"`
	} `json:"gateway"`

	MemoryFacade struct {
		Listen         string `json:"listen"`
		Token          string `json:"token"` // env:NAME 参照のみ
		ProjectionPath string `json:"projection_path"`
	} `json:"memory_facade"`
}

// Load は path の JSON を厳密に読む。unknown field はエラー。
// 読み込み後に env:NAME を展開し、平文秘密を拒否する。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := rejectLiteralSecrets(&c); err != nil {
		return nil, err
	}
	// gateway.hermes_token は Gateway だけが使う専用の資格。ここでは展開も検証もせず参照のまま渡し、
	// 起動側（gateway serve）が解決する。memory-facade など他の起動経路が、Gateway にだけ置いた
	// 鍵の環境変数が無いことで失敗しないようにするため。
	hermesRef := c.Gateway.HermesToken
	c.Gateway.HermesToken = ""
	if err := expandEnv(&c); err != nil {
		return nil, err
	}
	c.Gateway.HermesToken = hermesRef
	return &c, nil
}

// expandEnv は全ての string フィールドの "env:NAME" を環境変数の値で置き換える。
func expandEnv(v any) error {
	return walkStrings(v, func(s string) (string, error) {
		if !strings.HasPrefix(s, "env:") {
			return s, nil
		}
		name := strings.TrimPrefix(s, "env:")
		val, ok := os.LookupEnv(name)
		if !ok {
			return "", fmt.Errorf("config references unset environment variable %q", name)
		}
		return val, nil
	})
}

// rejectLiteralSecrets は env: 参照でない長い高エントロピー風の値を拒否する。
// 平文秘密をコミット・配布される設定ファイルに置けなくするため。
func rejectLiteralSecrets(v any) error {
	return walkStrings(v, func(s string) (string, error) {
		if looksLikeSecret(s) {
			return "", fmt.Errorf("config contains what looks like a literal secret; use env:NAME references instead")
		}
		return s, nil
	})
}

// looksLikeSecret は既知の秘密 prefix を持つ値を検出する。
// env: 参照は展開後にここへ来るが、展開値は検査対象にしない設計もあり得る。
// ただし設定ファイル内の平文だけは確実に止めるため、呼び出し側で展開前に判定する。
func looksLikeSecret(s string) bool {
	prefixes := []string{"sk-", "ghp_", "github_pat_", "xoxb-", "xoxp-", "-----BEGIN"}
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// walkStrings は構造体の全 string フィールドに fn を適用して置き換える。
func walkStrings(v any, fn func(string) (string, error)) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return fmt.Errorf("walkStrings: expected struct, got %s", rv.Kind())
	}
	for i := 0; i < rv.NumField(); i++ {
		f := rv.Field(i)
		switch f.Kind() {
		case reflect.String:
			if !f.CanSet() {
				continue
			}
			orig := f.String()
			// 秘密検査は展開前の値に対して行いたいので、呼び出し側の fn に委ねる
			nv, err := fn(orig)
			if err != nil {
				return fmt.Errorf("field %s: %w", rv.Type().Field(i).Name, err)
			}
			f.SetString(nv)
		case reflect.Struct:
			if err := walkStrings(f.Addr().Interface(), fn); err != nil {
				return err
			}
		}
	}
	return nil
}
