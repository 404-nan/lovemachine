package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// GenesisPrevHash は chain 先頭レコードの prev_hash（64個のゼロ）。
const GenesisPrevHash = "0000000000000000000000000000000000000000000000000000000000000000"

// hash chain の canonical serialization 定義:
//
//	hash = sha256hex( canonical || prev_hash )
//
// canonical は「hash フィールドを除いたレコード」の UTF-8 JSON を
// encoding/json で struct フィールド宣言順に compact marshal したもの
// （map は使わずキー順を構造体で固定する。HTML escaping は encoding/json 既定）。
// prev_hash は ASCII の 64 桁 hex 文字列をそのまま連結する。
// この直列化以外の解釈を許さないため、検証側は必ず同じ struct から再構築する。

// ChainHash は prev_hash と canonical レコード直列化からレコード hash を計算する。
func ChainHash(prevHash string, canonical []byte) string {
	h := sha256.New()
	h.Write(canonical)
	h.Write([]byte(prevHash))
	return hex.EncodeToString(h.Sum(nil))
}

// ChainRecord は検証対象の1レコード。Canonical は hash/prev_hash を除いた
// レコードの canonical serialization（上記定義）。
type ChainRecord struct {
	Seq       int64
	PrevHash  string
	Hash      string
	Canonical []byte
}

// VerifyChain は hash chain 全体を検証する。
// records は seq 昇順で chain の先頭から渡すこと。
// 検出できる異常: レコード改ざん（hash 不一致）、途中レコード削除
// （prev_hash の連鎖断絶）、順序不正（seq の非単調増加）。
func VerifyChain(records []ChainRecord) error {
	prev := GenesisPrevHash
	var prevSeq int64
	for i, r := range records {
		if i > 0 && r.Seq <= prevSeq {
			return fmt.Errorf("chain order broken at seq %d (after seq %d)", r.Seq, prevSeq)
		}
		if r.PrevHash != prev {
			return fmt.Errorf("chain link broken at seq %d: prev_hash mismatch (missing or reordered record)", r.Seq)
		}
		if got := ChainHash(r.PrevHash, r.Canonical); got != r.Hash {
			return fmt.Errorf("chain tampered at seq %d: hash mismatch", r.Seq)
		}
		prev = r.Hash
		prevSeq = r.Seq
	}
	return nil
}
