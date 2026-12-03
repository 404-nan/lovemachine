# ADR 0005: 記憶の第3世代（置き換え・名前のつながり・意味の見方・書く側）

Status: proposed（設計。実装は別の担い手が `feat/memory-gen3` で行い、確認してから accepted にする）

## 背景

ADR 0003 の recall は、文字と語の2つの見方を融合し、予算内の行だけを返す。手元の記憶テスト（非公開、50問）では普通の質問文で上位3件に 36/47 問が入るが、次の4つで Hindsight・mem0・Obsidian 系（basic-memory など）の水準に届いていない。

1. 古い行が先に来る。新しい行が古い行を置き換えたことを recall が知らない（更新の問 10 問中 3 問で古い行が正解より上）。
2. 意味の見方が無い。言葉が違う言い換えに弱い（mem0・Hindsight は埋め込み検索を持つ）。
3. 書く側が追記だけ。mem0 の「追加・更新・削除・何もしない」に当たる、古い事実を退かせる書き方が無い。
4. つながりをたどれない。Obsidian のリンクや Hindsight の実体グラフのように、ある名前から関係する行と隣の名前を引けない。

制約は変えない。Markdown が正本、索引は作り直せる手元のキャッシュ、外のサービスに記憶を送らない、お金のかかるものを使わない、pure Go（埋め込みモデルだけは手元の別プログラム）。

## 決めたこと

### 1. 行が書かれた日（`wdate`）

- 索引の schema を `2` に上げ、`lines` に `wdate integer`（yyyymmdd）を足す。
- ファイルを索引するとき `git -C <repo> blame --line-porcelain -- <file>` の `committer-time` から行ごとの日を取る。git でない、または失敗したときはファイルの更新日をすべての行に使う。未 commit の行は今日。
- 行の「効く日」は `max(date, wdate)`。`date` は今までどおり行の中に書かれた一番新しい日付。新しさの加点と、下の置き換えはこの効く日を使う。

### 2. 名前の索引（実体）

- 新しい表 `ent(name text, id integer)`、`name` と `id` に索引。ファイルを落とすときは一緒に消す。
- 行から取る名前（小文字にし、前後の `.-/_` を落とし、1行の中で重複させない）:
  - `[[リンク]]` の中身（`|` と `#` より前）
  - `#数字`（issue や PR の番号）
  - 英数字の名前 `[A-Za-z][A-Za-z0-9_.\-/]*[A-Za-z0-9]` で3文字以上。ただし英語の機能語と、7文字以上の16進っぽい id（commit など）は除く（それらは trigram の見方で完全一致に当たる）
  - kagome で 名詞-固有名詞、または3文字以上のカタカナだけの名詞（英字を含むものは除く）
- 問い合わせからも同じ規則で名前を取り、それを含む行を「名前の見方」として3つ目の順位表にする。行の点は、含む名前ごとに `1 + 1/(1+df)`（df はその名前を含む行の数）を足す。全行の 8% より多く出る名前は使わない。同点は効く日が新しい順。上位30件。
- recall の融合は今の RRF（k=60）に、この3つ目（と下の4つ目）の表を足すだけにする。

### 3. 置き換え（読むとき）

- 融合した上位30件の中で、2行 a（効く日が古い）と b（新しい）が次をすべて満たすとき、b は a を置き換えたとみなす。
  - 同じ名前を1つ以上共有し、その名前が問い合わせの名前に含まれる（問い合わせに名前が無いときは、df が全行の 1% 以下の名前を共有する）
  - 名前を除いた内容語の Jaccard が 0.15 以上
  - 効く日が1日以上離れている
- 置き換えられた a が b より上にあるときは、b の点を a の点より少しだけ上にする（行を消さない。並べ替えだけ）。a の hit には `superseded_by: "<file>:<line>"` を付ける。
- 行の中の明示の印も見る。`[superseded YYYY-MM-DD]`、`[retracted YYYY-MM-DD]`、`- ~~` で始まる行は `retired: true` とし、同じ問い合わせの退いていない行すべてより下に置く。
- しきい値（0.15、1日、8%、1%）は記憶テストで決め直してよい。決め直したら、この ADR に値と理由を書く。

### 4. 意味の見方（埋め込み、既定は使わない）

- `Embedder` interface（`Name() string`、`Embed([]string) ([][]float32, error)`）を足す。
- `CommandEmbedder`: 手元のプログラムに標準入力で `{"texts":[...],"model":"..."}` を渡し、標準出力の `{"vectors":[[...],...]}` を受け取る。環境変数 `LOVE_EMBED_CMD`（コマンド行）と `LOVE_EMBED_MODEL` で有効になる。未設定なら今までどおり（埋め込みは一切走らない）。
- 新しい表 `vec(id integer primary key, v blob)`（float32 の little endian、正規化済み）。`meta` に `embed_model` を持ち、モデル名が変わったら全部作り直す。足りない行だけを 256 件ずつ埋め込む。
- 問い合わせを埋め込み、全行と内積を取る総当たりで上位30件を4つ目の順位表にする（数千行なら十分速い。近似索引は要らない）。
- `contrib/embed/fastembed_embed.py` を足す。fastembed のローカルモデル（既定 `sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2`、`--model` で変えられる。e5 系は `query: `/`passage: ` を付ける）で上の入出力を満たす。ネットはモデルを最初に落とすときだけ。

### 5. 書く側（mem0 の追加・更新・削除に当たるもの）

判断はそれを呼ぶ AI がする（mem0 の中の LLM の役。LoveMachine は追加の LLM を呼ばない。だから費用がかからない）。LoveMachine は候補を出し、書き換えを安全に行う。

- `memory.Remember(repo, file, text, source, confidence, when) (RememberResult, error)`
  - まず text で recall し、同じ名前を共有する行の中から内容語の Jaccard が 0.85 以上の行があれば、書かずに `action: "noop"` とその行を返す。
  - そうでなければ今の `Append` で追記し、`action: "add"` と、置き換え候補（名前を共有し Jaccard 0.3 以上の行、最大5件、`file`・`line`・`text`）を `similar` で返す。
- `memory.Supersede(repo, refs []Ref, by string, when) ([]string, error)`
  - `Ref` は `{file, line, expect}`。`expect` はその行に含まれているはずの文字列で、無ければ何も書かずにエラー（行がずれた場合の事故を防ぐ）。
  - 標準の記録行（`- YYYY-MM-DD: 事実 [source: ...]`）なら、日付の `: ` の直後に `[superseded YYYY-MM-DD] ` を入れる（既存の `parseEntry` が壊れない位置）。`by` が空なら `[retracted YYYY-MM-DD] `。それ以外の行は行頭の `- ` の後に同じ印を入れる。すでに印がある行は変えない。
  - 書き込みは `Append` と同じロックと atomic write を使う。秘密の走査も同じ。
- CLI: `love memory remember <file.md> <text> --source ... [--confidence ...] [--json]`、`love memory supersede <file:line> --expect <文字列> [--by <file:line>]`。
- MCP: `memory_remember`、`memory_supersede`。説明文に「先に memory_recall で古い行を確かめ、置き換えるなら memory_supersede を呼ぶ」と書く。

### 6. つながり

- `memory.Related(repo, name, opt) (RelatedResult, error)`: その名前を含む行を効く日の新しい順に（既定20件、`retired` 付き）、同じ行に出る名前を回数の多い順に15件。グラフを1歩たどることに当たる。
- CLI `love memory related <name> [--json]`、MCP `memory_related`。

### 返す形

`RecallHit` に `date`（効く日、yyyymmdd）、`retired`、`superseded_by` を足す（JSON は空なら省く）。既存の項目は変えない。

## 受け入れ条件

- `go vet ./...`、`go test -race -count=1 ./...`、`go build ./cmd/love` が通る。go.mod の `go 1.25.0` を変えない。新しい外部ネットワーク依存を足さない。
- テストはすべて作り話のデータで書く。少なくとも次を確かめる。
  - git の一時リポジトリで、古い日に commit した行と新しい日に commit した行が同じ名前で矛盾するとき、新しい行が上に来て古い行に `superseded_by` が付く
  - `[superseded ...]` の行が退く
  - 名前の見方だけで当たる問い合わせ（言葉は違うが同じ固有名詞）が当たる
  - 偽の `Embedder` を渡すと4つ目の表が効き、モデル名を変えると作り直される。`LOVE_EMBED_CMD` が無ければ埋め込みは呼ばれない
  - `Remember` の noop と add、`Supersede` の expect 不一致エラーと印の位置、`parseEntry` が印付きの行を読めること
  - `Related` の行の順と隣の名前
- 手元の記憶テスト（非公開。リポジトリには入れない）で、更新の問で古い行が先に来る数が 3/10 から減り、上位3件の数が3通り（同じ言葉・言い換え・普通の質問文）とも今より下がらないこと。この確認は設計した側が行う。

## 結果

- 置き換えが「読むときの並べ替え」と「書くときの明示の印」の2段になる。印の無い古い行も、名前と日付で後ろに回る。
- 意味の見方は入れた人だけが使う。入れないときの速さと大きさは今と同じ。
- 書く側の判断は呼ぶ AI に任せるので、LoveMachine 自身は LLM を呼ばず、費用も外への送信も増えない。
