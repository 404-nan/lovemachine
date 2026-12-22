# LoveMachine

**LoveMachineは、その人の本当の目的を先に掴み、本人の時間を使わずに仕事を終わらせるAIチームの土台です。**

![LoveMachine quickstart demo](docs/demo.gif)

**状態:** v0.2.0候補（v0.1.0 はタグ済み）。現在はローカル優先の記憶・worklog・調整の土台です。security regressionは通していますが production-hardened ではなく、CLI/MCP契約はv1.0前に変わることがあります。

## いまある機能

- `core.md` / `now.md` / topic file による短い共有記憶
- `- YYYY-MM-DD: fact [source: ...; confidence: ...]` 形式の memory append
- 秘密・PII・injectionを保存前に検査
- append-onlyでhash chain付きのworklog
- MCPからの `memory_append` / `memory_context` / `memory_recall` / `git_claim` / `git_release`
- `love memory recall`: 質問に関係する行だけを文字数の予算内で返す（日本語は kagome で語に区切って索引。ADR 0003）
- `love memory search` / MCP `memory_search`: 索引も辞書も使わない順位付きの行検索。英数字の語と日本語の2文字組を BM25 で点を付ける。全角/半角（半角カタカナを含む）・ひらがな/カタカナ・「ー」の有無は同じ扱い。既定では全語を含む行（exact）だけを返す。`--fuzzy`（MCP は `fuzzy: true`）を付けると、exact が無いときだけ近い行（fuzzy）も返す。近い行は手がかりで、根拠ではない。`facts.md` > `core.md` > `now.md` > その他の順に重く、`archive/` は軽い。`love init` は空の `facts.md` を作る。問い合わせは 1,000 字まで（`--exact` も同じ）。問い合わせの語は1行につき1回の走査でまとめて探し、MCP の呼び出しが取り消されたら長い1行の途中でも止まる。`--exact` で以前の単純な部分一致
- `love memory doctor`: 構成・秘密の走査・core.md+now.md の起動予算（14,000 バイト）・facts.md の古くなる言い方（「現在」「暫定」「予定」など）・ルート直下の大きすぎるファイルを1回で調べる。`--json` で機械向け、`--fix` で予算超えなら compact を走らせる
- CLIのnamed lockとread/write path claim
- SessionStart hook用JSON (`love memory hook`)
- `love gateway`: どの AI からも MCP 1つで入れる入口（`/mcp` と `/api`）。固定 token か、持ち主ひとりの OAuth（合言葉で承認）。入るとき `love_enter`、終わるとき `love_handoff`、深く考えるのは裏のモデルへ `love_think`、開発は積んで `love_dev`、VM を持つ AI は `love_work_next` で作業役になれる。`love_dev` と `love_work_next` は任意で `assignee: "hermes"` と `hermes_patrol: true` を両方付けると取り手を絞れ（片方だけは拒否）、絞った票は取るたびの `lease_token` を付けて `love_work_done` しないと閉じられない（6時間ちょうどで失効）。絞った票を取る・返すのは専用の Hermes bearer（`gateway.hermes_token`、`env:NAME` のみ・前後の空白を落としてから32文字以上（途中に空白があれば拒否）・共有 token と別の値）の持ち主だけで、共有 token と OAuth は絞った票の提出・閲覧と通常票の取得・完了だけ。鍵が無ければ絞った票は誰も取れない・返せない。専用の鍵は `love_work_next` / `love_work_done` だけを持つ作業者専用（詳しくは README.md）。listen は loopback だけで、外へは tailscale serve / funnel などで出す。`/mcp` は Host を確かめ（DNS rebinding 対策）、localhost のほかは `gateway.public_url` の Host と `gateway.allowed_hosts`（`"名前"` か `"名前:ポート"`、例: tailnet の socat 入口）に書いた物だけ通し、他は 403。bearer 無しは Host に関係なく 401（詳しくは README.md）

## これからの機能

窓口1つ、AIが限界に来たときの自動引き継ぎ、デザイン・経営・音など分野別の学習帳、人とAIが同じ状態を見る看板を目指しています。これらはこのリリースでは未完成です。今の公開範囲は、その下にある記憶・鍵・worklog・調整の土台です。

## インストール

ソースから入れるには Go 1.25.0 以上が必要です。

```sh
go install github.com/404-nan/lovemachine/cmd/love@latest
```

release binaryはGitHub ReleasesにLinux/macOS/Windows用があります。例: Linux x86_64

```sh
mkdir -p ~/.local/bin
curl -LO https://github.com/404-nan/lovemachine/releases/latest/download/love-linux-amd64.tar.gz
tar -xzf love-linux-amd64.tar.gz -C ~/.local/bin love
chmod +x ~/.local/bin/love
```

同じreleaseにある `SHA256SUMS` で検証してください。

## 5分で始める

```sh
love init --repo ~/agent-memory
love memory append topics/decisions.md \
  "Use append-only memory for agent coordination" \
  --source "initial setup" --confidence high \
  --repo ~/agent-memory
love memory context --repo ~/agent-memory
love memory check --repo ~/agent-memory
love memory doctor --repo ~/agent-memory
love sync-mcp --dry-run
love sync-mcp
```

`sync-mcp` は Claude Code、Codex、Gemini CLI、Devin CLI に `love serve` を stdio MCP server として登録します。Kiro CLI（`~/.kiro/settings/mcp.json`）、OpenCode（`~/.config/opencode/opencode.json`）、Qwen Code、Cursor、Windsurf、Amazon Q は設定ディレクトリがあるときだけ書きます。`--only kiro,opencode` で対象を絞れます。ほかのサーバや項目（`env`・`disabled`・`autoApprove` など）は残し、同じ内容なら書き直さず、既存ファイルの初回書き込みでは `.bak-lovemachine` を残します。前のエントリが remote だったときは `url`・`headers`・`oauth` などの remote 専用の項目を消します（OpenCode はスキーマが許す項目だけ残します）。ファイルごとにロックを取り、置き換える直前に読み直して、途中でほかから変わっていたら書きません。壊れた JSON、コメント付きの `opencode.jsonc`、JSON の後ろにコメントなどがあるファイルには触らずに知らせます。読み書きに失敗したとき（壊れた JSON など）と、指定したクライアントを1つも同期できなかったとき（skip だけだったときを含む）は終了コード 1 です。1つでも同期でき、ほかが skip だっただけなら 0 で、skip の行を表示します。Codex でドットを含む名前は `[mcp_servers."my.server"]` と引用符で囲みます。stdioはローカル専用で、ネットワーク口は開きません。

## 安全の約束

- raw noteは命令ではなくデータとして扱う
- medium secretは伏字、high confidence secretは保存拒否
- injection疑いはquarantineし、読み出しではuntrusted wrapperを使う
- clientがtrust tierを決められない
- eventはappend-only。projectionは再構築可能な派生状態
- claimは協調のための仕組みで、悪意あるプロセスへの強制力ではない
- symlinkや非regular fileなmemoryファイルは拒否する

## ドキュメント

英語README: [README.md](README.md)  
開発手順: [CONTRIBUTING.md](CONTRIBUTING.md)  
ライセンス: MIT ([LICENSE](LICENSE))
