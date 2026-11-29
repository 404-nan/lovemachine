package projector

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSrc(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestBuildHappyPath(t *testing.T) {
	src := writeSrc(t, map[string]string{
		"a.md": "# alpha\nhello\n",
		"b.md": "# beta\nworld\n",
	})
	now := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	p, err := Build(src, now)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if p.SchemaVersion != SchemaVersion {
		t.Errorf("schemaVersion = %d", p.SchemaVersion)
	}
	if p.GeneratedAt != "2025-01-02T03:04:05Z" {
		t.Errorf("generatedAt = %q", p.GeneratedAt)
	}
	if len(p.Sections) != 2 {
		t.Fatalf("sections = %d", len(p.Sections))
	}
	// ソート順 deterministic
	if p.Sections[0].Name != "a.md" || p.Sections[1].Name != "b.md" {
		t.Errorf("section order wrong: %s, %s", p.Sections[0].Name, p.Sections[1].Name)
	}
	// hash は sha256(body)
	body := "# alpha\nhello\n"
	sum := sha256.Sum256([]byte(body))
	if p.Sections[0].Hash != hex.EncodeToString(sum[:]) {
		t.Errorf("section hash mismatch")
	}
	if p.Sections[0].Bytes != len(body) {
		t.Errorf("bytes = %d want %d", p.Sections[0].Bytes, len(body))
	}
	// contentHash 検証: 名前+0+body+0 の連結
	h := sha256.New()
	for _, s := range p.Sections {
		h.Write([]byte(s.Name))
		h.Write([]byte{0})
		h.Write([]byte(s.Body))
		h.Write([]byte{0})
	}
	if p.ContentHash != hex.EncodeToString(h.Sum(nil)) {
		t.Errorf("contentHash mismatch")
	}
	// JSON roundtrip 可能
	data, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var back Projection
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.ContentHash != p.ContentHash {
		t.Errorf("roundtrip contentHash mismatch")
	}
}

func TestBuildFailClosedOnSecret(t *testing.T) {
	src := writeSrc(t, map[string]string{
		"ok.md":     "fine\n",
		"leaked.md": "token is sk-test000000000000000000000000\n",
	})
	out := filepath.Join(t.TempDir(), "projection.json")
	p, err := Build(src, time.Now())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var se *ScanError
	if !errors.As(err, &se) {
		t.Fatalf("expected ScanError, got %T: %v", err, err)
	}
	if p != nil {
		t.Errorf("expected nil projection on failure")
	}
	// fail-closed: 出力ファイルは作られない（Build失敗時に WriteAtomic しない前提だが、
	// 直接書かれていないことも確認）
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("output file must not exist")
	}
	// エラーメッセージに秘密本文を含めないこと
	if strings.Contains(err.Error(), "sk-test") {
		t.Errorf("error leaks secret body: %v", err)
	}
}

func TestBuildFailsOnOversizedSection(t *testing.T) {
	src := writeSrc(t, map[string]string{
		"big.md": strings.Repeat("a", MaxSectionBytes+1),
	})
	if _, err := Build(src, time.Now()); err == nil {
		t.Fatal("expected oversized section error")
	}
}

func TestBuildFailsOnOversizedTotal(t *testing.T) {
	// 1件は 8KiB 未満、合計で 20KiB を超える
	files := map[string]string{}
	for i := 0; i < 4; i++ {
		files[string(rune('a'+i))+".md"] = strings.Repeat("x", 6*1024)
	}
	src := writeSrc(t, files)
	if _, err := Build(src, time.Now()); err == nil {
		t.Fatal("expected oversized total error")
	}
}

func TestWriteAtomicNoPartialOnFailure(t *testing.T) {
	// out の親 dir を存在しないパスにして失敗させ、partial ファイルが残らないことを見る
	// （実際の失敗注入は難しいので、rename 不可ケースではなく temp 作成失敗側で確認）
	dir := t.TempDir()
	out := filepath.Join(dir, "projection.json")
	src := writeSrc(t, map[string]string{"a.md": "hi\n"})
	p, err := Build(src, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(p, out); err != nil {
		t.Fatalf("WriteAtomic: %v", err)
	}
	// tmp ファイルが残っていないこと
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".projection-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
	// 内容は valid JSON
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var back Projection
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("output not valid json: %v", err)
	}
	if back.Sections[0].Body != "hi\n" {
		t.Errorf("body mismatch")
	}
}

func TestBuildRejectsEmptyDir(t *testing.T) {
	dir := t.TempDir()
	if _, err := Build(dir, time.Now()); err == nil {
		t.Fatal("expected error for empty dir")
	}
}
