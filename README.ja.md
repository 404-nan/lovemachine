# LoveMachine

**LoveMachineは、その人の本当の目的を先に掴み、本人の時間を使わずに仕事を終わらせるAIチームの土台です。**

![LoveMachine quickstart demo](docs/demo.gif)

**状態:** v0.1.0候補。現在はローカル優先の記憶・worklog・調整の土台です。security regressionは通していますが production-hardened ではなく、CLI/MCP契約はv0.1.0前に変わることがあります。

## いまある機能

- `core.md` / `now.md` / topic file による短い共有記憶
- `- YYYY-MM-DD: fact [source: ...; confidence: ...]` 形式の memory append
- 秘密・PII・injectionを保存前に検査
- append-onlyでhash chain付きのworklog
- MCPからの `memory_append` / `memory_context` / `memory_recall` / `memory_remember` / `memory_supersede` / `memory_related` / `git_claim` / `git_release`
- `love memory recall`: 質問に関係する行だけを文字数の予算内で返す（日本語は kagome で語に区切って索引。ADR 0003）
- CLIのnamed lockとread/write path claim
- SessionStart hook用JSON (`love memory hook`)
- `love gateway`: どの AI からも MCP 1つで入れる入口（`/mcp` と `/api`）。固定 token か、持ち主ひとりの OAuth（合言葉で承認）。入るとき `love_enter`、終わるとき `love_handoff`、深く考えるのは裏のモデルへ `love_think`、開発は積んで `love_dev`、VM を持つ AI は `love_work_next` で作業役になれる。listen は loopback だけで、外へは tailscale serve / funnel などで出す（詳しくは README.md）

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
love sync-mcp --dry-run
love sync-mcp
```

`sync-mcp` は Claude Code、Codex、Gemini CLI、Devin CLI に `love serve` を stdio MCP server として登録します。stdioはローカル専用で、ネットワーク口は開きません。

## 記憶の第3世代

`memory_recall` は文字と語に加えて、行が書かれた日・名前の索引・明示の退避印・読むときの置き換え判定を使います。`memory_remember` は似た行を返し、重複は書きません。`memory_supersede` は `expect` が今の行と合わないときは何も書かず、古い事実へ `[superseded YYYY-MM-DD]` または `[retracted YYYY-MM-DD]` を付けます。`memory_related` は名前から新しい行と隣の名前をたどります。

意味の見方は既定では動きません。使うときだけ、同じ機械の埋め込みコマンドを `LOVE_EMBED_CMD` と `LOVE_EMBED_MODEL` で指定します。`contrib/embed/fastembed_embed.py` はローカルの fastembed を使い、モデルの初回取得だけネットワークを使います。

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
