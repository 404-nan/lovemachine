package memory

import (
	"context"
	"unicode/utf8"
)

// stopper checks a context every stopEvery units of work, so long loops
// (one huge line included) notice a cancel quickly without paying for a
// ctx.Err call per byte. A nil *stopper never stops.
type stopper struct {
	ctx     context.Context
	left    int
	stopped bool
}

const stopEvery = 1 << 16

func newStopper(ctx context.Context) *stopper { return &stopper{ctx: ctx, left: stopEvery} }

// step records n units of work and reports whether the search must stop.
func (s *stopper) step(n int) bool {
	if s == nil {
		return false
	}
	if s.stopped {
		return true
	}
	s.left -= n
	if s.left <= 0 {
		s.left = stopEvery
		s.stopped = s.ctx.Err() != nil
	}
	return s.stopped
}

// matcher finds every one of a set of byte patterns in one pass over a text
// (Aho-Corasick, as a full transition table). Cost is linear in the text no
// matter how many patterns there are.
type matcher struct {
	next [][256]int32
	out  [][]int32 // pattern ids that end at each state
	plen []int     // pattern length in runes
}

func newMatcher(patterns [][]byte) *matcher {
	if len(patterns) == 0 {
		return nil
	}
	m := &matcher{next: make([][256]int32, 1), out: make([][]int32, 1)}
	for id, p := range patterns {
		s := int32(0)
		for _, b := range p {
			if m.next[s][b] == 0 {
				m.next = append(m.next, [256]int32{})
				m.out = append(m.out, nil)
				m.next[s][b] = int32(len(m.next) - 1)
			}
			s = m.next[s][b]
		}
		m.out[s] = append(m.out[s], int32(id))
		m.plen = append(m.plen, utf8.RuneCount(p))
	}
	// Breadth-first: fill missing transitions from the failure state and
	// add the failure state's outputs.
	fail := make([]int32, len(m.next))
	queue := make([]int32, 0, len(m.next))
	for b := 0; b < 256; b++ {
		if s := m.next[0][b]; s != 0 {
			queue = append(queue, s)
		}
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		m.out[s] = append(m.out[s], m.out[fail[s]]...)
		for b := 0; b < 256; b++ {
			t := m.next[s][b]
			if t == 0 {
				m.next[s][b] = m.next[fail[s]][b]
				continue
			}
			fail[t] = m.next[fail[s]][b]
			queue = append(queue, t)
		}
	}
	return m
}

// scratch keeps per-scan "already found" marks so one matcher can be shared
// by goroutines without allocating per line.
type scratch struct {
	seen  []uint32
	stamp uint32
}

func (sc *scratch) reset(n int) {
	if len(sc.seen) < n {
		sc.seen = make([]uint32, n)
	}
	sc.stamp++
	if sc.stamp == 0 { // wrapped: clear and start again
		clear(sc.seen)
		sc.stamp = 1
	}
}

// allRunes reports whether every pattern occurs in r and the rune index of
// the earliest first occurrence. It stops as soon as all are found, or with
// all=false when st says to stop.
func (m *matcher) allRunes(r []rune, sc *scratch, st *stopper) (first int, all bool) {
	if m == nil {
		return -1, true
	}
	sc.reset(len(m.plen))
	left, first := len(m.plen), -1
	// Empty patterns end at the root and match at 0, like strings.Index.
	for _, id := range m.out[0] {
		sc.seen[id] = sc.stamp
		first = 0
		if left--; left == 0 {
			return 0, true
		}
	}
	var buf [utf8.UTFMax]byte
	s := int32(0)
	for i, c := range r {
		if i&0xFFF == 0 && st.step(0x1000) {
			return first, false
		}
		n := utf8.EncodeRune(buf[:], c)
		for _, b := range buf[:n] {
			s = m.next[s][b]
		}
		// Patterns are whole runes and the text is valid UTF-8, so a match
		// can only end on the last byte of a rune.
		for _, id := range m.out[s] {
			if sc.seen[id] == sc.stamp {
				continue
			}
			sc.seen[id] = sc.stamp
			if at := i - m.plen[id] + 1; first < 0 || at < first {
				first = at
			}
			if left--; left == 0 {
				return first, true
			}
		}
	}
	return first, false
}

// byteScan checks whether every pattern occurs in a text fed to it one
// chunk at a time (the state carries across chunks).
type byteScan struct {
	m    *matcher
	sc   *scratch
	s    int32
	left int
}

func (m *matcher) start(sc *scratch) *byteScan {
	if m == nil {
		return &byteScan{}
	}
	sc.reset(len(m.plen))
	b := &byteScan{m: m, sc: sc, left: len(m.plen)}
	for _, id := range m.out[0] { // empty patterns always match
		sc.seen[id] = sc.stamp
		b.left--
	}
	return b
}

// feed scans p and reports whether every pattern has now been seen.
func (b *byteScan) feed(p string) bool {
	if b.left == 0 {
		return true
	}
	s, m, sc := b.s, b.m, b.sc
	for i := 0; i < len(p); i++ {
		s = m.next[s][p[i]]
		for _, id := range m.out[s] {
			if sc.seen[id] != sc.stamp {
				sc.seen[id] = sc.stamp
				if b.left--; b.left == 0 {
					return true
				}
			}
		}
	}
	b.s = s
	return false
}

// dedupe drops repeated patterns (a repeated word must not count twice).
func dedupe(ps [][]byte) [][]byte {
	seen := map[string]bool{}
	out := ps[:0:0]
	for _, p := range ps {
		if !seen[string(p)] {
			seen[string(p)] = true
			out = append(out, p)
		}
	}
	return out
}
