package store

import (
	"testing"
	"time"
)

func TestIDUniqueness(t *testing.T) {
	const n = 100_000
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		id, err := NewID()
		if err != nil {
			t.Fatal(err)
		}
		if len(id) != 26 {
			t.Fatalf("id length = %d, want 26", len(id))
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate id at iteration %d: %s", i, id)
		}
		seen[id] = struct{}{}
	}
}

func TestIDRoughlyTimeOrdered(t *testing.T) {
	// 時刻が進めば辞書順でも後ろになる（ミリ秒が異なる限り単調）
	const n = 200
	prev, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		time.Sleep(time.Millisecond)
		id, err := NewID()
		if err != nil {
			t.Fatal(err)
		}
		if id <= prev {
			t.Fatalf("ids not time-ordered at %d: %s <= %s", i, id, prev)
		}
		prev = id
	}
}

func TestIDAtSameMillisecondDistinct(t *testing.T) {
	// 同一時刻でも乱数部で衝突しない
	now := time.Now()
	a, err := NewIDAt(now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewIDAt(now)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Errorf("same-millisecond ids must differ: %s", a)
	}
	// 時刻 prefix は同じはず（48bit の時刻は先頭 9 文字に完全に収まる。
	// 10 文字目は時刻 3bit + 乱数 2bit の混在なので比較しない）
	if a[:9] != b[:9] {
		t.Errorf("same-millisecond ids must share time prefix: %s vs %s", a, b)
	}
}
