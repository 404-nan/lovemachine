package store

import (
	"crypto/rand"
	"fmt"
	"time"
)

// crockford base32（ULID 互換）。時刻ソート可能な推測困難ID。
const crockfordAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewID は ULID 互換の 26 文字 ID を返す。
// 上位 48bit が Unix ミリ秒の時刻（big endian）、残り 80bit は crypto/rand。
// 同一ミリ秒の単調性は保証しないが、辞書順は概ね時系列と一致する。
func NewID() (string, error) {
	return NewIDAt(time.Now())
}

// NewIDAt は指定時刻で ID を生成する。テスト用に分離。
func NewIDAt(t time.Time) (string, error) {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	// 48bit の時刻を先頭6バイトに詰める
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	if _, err := rand.Read(b[6:]); err != nil {
		return "", fmt.Errorf("generate id randomness: %w", err)
	}
	return encodeBase32(b[:]), nil
}

// encodeBase32 は 16 バイトを 26 文字の crockford base32 に変換する。
func encodeBase32(b []byte) string {
	out := make([]byte, 26)
	// 128bit を 5bit ずつ読む。先頭 2bit は常に 0（ULID 仕様と同様の丸め）。
	bitPos := 0
	for i := 0; i < 26; i++ {
		byteIdx := bitPos / 8
		bitOff := bitPos % 8
		var v byte
		if bitOff <= 3 {
			v = (b[byteIdx] >> (3 - bitOff)) & 0x1f
		} else {
			hi := uint16(b[byteIdx])
			var lo uint16
			if byteIdx+1 < len(b) {
				lo = uint16(b[byteIdx+1])
			}
			w := (hi << 8) | lo
			v = byte((w >> (11 - bitOff)) & 0x1f)
		}
		out[i] = crockfordAlphabet[v]
		bitPos += 5
	}
	// 26文字目は 128bit を 2bit はみ出すが、はみ出し分は 0 パディングで埋める
	return string(out)
}
