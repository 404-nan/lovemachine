# LoveMachine

**LoveMachine is the foundation for AI teams that first understand a person's real goal and finish the work without consuming that person's time.**

![LoveMachine quickstart demo](docs/demo.gif)

**Status:** v0.1.0 candidate. The current release is a small local-first memory, worklog, and coordination foundation. It is security-tested but not production-hardened, and the CLI/MCP contracts may still change before v0.1.0.

## What exists today

- **Portable shared memory** — short `core.md` / `now.md` / topic files that agents read first, plus standardized one-line memory entries
- **Append-only worklog** — tamper-evident operational events with trust, provenance, hash-chain verification, and untrusted-data handling
- **Secret/injection scanning** — known credential formats, high-entropy tokens, common obfuscations, PII hints, and instruction-like content are checked before storage
- **Coordination claims** — local named locks and read/write path claims that reduce overlapping agent work
- **MCP + CLI** — one local `love` binary for Claude Code, Codex, Gemini CLI, Devin CLI, and shell scripts

## What is still ahead

LoveMachine is being built toward a single front door for work, automatic handoff when an agent reaches its limits, separate learning ledgers for areas such as design/business/sound, and a dashboard where both people and agents can inspect the same state. Those pieces are not complete in this release; this repository currently provides the memory, keys, worklog, and coordination foundation underneath them.

## Install

Requires Go 1.25.0 or newer for source installation.

### Go install

```sh
go install github.com/404-nan/lovemachine/cmd/love@latest
```

Make sure `$(go env GOPATH)/bin` is on your `PATH`.

### Release binary

Linux x86_64:

```sh
mkdir -p ~/.local/bin
curl -LO https://github.com/404-nan/lovemachine/releases/latest/download/love-linux-amd64.tar.gz
tar -xzf love-linux-amd64.tar.gz -C ~/.local/bin love
chmod +x ~/.local/bin/love
```

macOS Apple Silicon:

```sh
mkdir -p ~/.local/bin
curl -LO https://github.com/404-nan/lovemachine/releases/latest/download/love-darwin-arm64.tar.gz
tar -xzf love-darwin-arm64.tar.gz -C ~/.local/bin love
chmod +x ~/.local/bin/love
```

Windows x86_64: download `love-windows-amd64.zip` from the [latest release](https://github.com/404-nan/lovemachine/releases/latest), extract `love.exe`, and put it on your `PATH`.

Verify the binary checksum with `SHA256SUMS` in the same release.

### Build from source

```sh
git clone https://github.com/404-nan/lovemachine.git
cd lovemachine
go build ./cmd/love
```

## Five-minute quickstart

```sh
# 1. Create a portable memory repository
love init --repo ~/agent-memory

# 2. Append one verified fact
love memory append topics/decisions.md \
  "Use append-only memory for agent coordination" \
  --source "initial setup" --confidence high \
  --repo ~/agent-memory

# 3. Read what agents receive at session start
love memory context --repo ~/agent-memory

# 4. Check layout and scan markdown for secrets/PII
love memory check --repo ~/agent-memory

# 5. Recall only the lines a question needs (index refreshes itself)
love memory recall --repo ~/agent-memory --budget 1000 "what did we decide about memory?"

# 6. Write MCP client configuration (inspect first with --dry-run)
love sync-mcp --dry-run
love sync-mcp
```

Restart your AI client after `sync-mcp`. The client launches `love serve` over stdio. Stdio is local-only; no network listener is opened.

## What agents can use over MCP

The stdio server currently exposes:

- ten append-only worklog tools (`work_session_start`, `work_post`, `work_append_event`, state/inbox/digest/note/chain tools)
- `memory_append` — standardized secret-scanned memory entries
- `memory_context` — core/now memory context
- `memory_recall` — the memory lines most relevant to a question, within a character budget (Japanese-aware; newer written dates, entity matches, explicit retirement, read-time supersede, and optional local embeddings are part of the ranking; see ADR 0005)
- `memory_remember` / `memory_supersede` — add one fact only when it is not already present, and mark replaced or retracted lines without rewriting history
- `memory_related` — follow one entity name to its newest lines and neighboring names
- `memory_list` / `memory_read` / `memory_search` — browse topic files
- `git_claim` / `git_release` — local path-scope coordination claims

The worklog keeps raw notes append-only, scans secrets and prompt-injection patterns before storage, redacts medium-confidence secrets, rejects high-confidence secrets, wraps untrusted full reads, and verifies hash-chain provenance.

## Optional local memory embeddings

Memory recall works without embeddings by default. To add the semantic rank, keep a local embedding command on the same machine and set both variables before starting the CLI or MCP server:

```sh
export LOVE_EMBED_CMD="python3 /path/to/contrib/embed/fastembed_embed.py"
export LOVE_EMBED_MODEL="sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2"
```

`contrib/embed/fastembed_embed.py` uses the local `fastembed` Python package. It downloads its model only on first use; memory text is not sent to an external service. e5-family models receive the required `query: ` and `passage: ` prefixes automatically. Use `--model` on the script (and the same `LOVE_EMBED_MODEL`) to choose another local model.

The write-side helpers are also available in the CLI:

```sh
love memory remember topics/decisions.md \
  "Use local memory embeddings" \
  --source "design review" --confidence high --repo ~/agent-memory
love memory supersede topics/decisions.md:12 \
  --expect "Use local memory embeddings" --repo ~/agent-memory
love memory related lovemachine --repo ~/agent-memory
```

`remember` reports near duplicates instead of writing them again. `supersede` refuses to write when `--expect` does not match the current line, so a shifted line number does not retire the wrong fact. Omit `--by` to mark a line as retracted.

## CLI coordination examples

```sh
# Serialize one command through a named lock
love git lock repo.example.write --timeout 30s -- git status

# Claim a write scope before editing (use a live owner pid)
love git claim --task my-task --path /path/to/repo --mode write --owner-pid $$

# Renew and release
love git heartbeat my-task
love git release my-task --reason done

# Inspect claims as JSON
love git claims
```

Claims are local coordination, not enforcement against a malicious process. They use atomic versioned state, fail closed on corrupt state, treat unknown process state conservatively, and never delete worktrees or rewrite git history.

## Client setup

`love sync-mcp` writes a managed `lovemachine` server entry for:

- Claude Code: `~/.claude.json`
- Codex: `~/.codex/config.toml`
- Gemini CLI: `~/.gemini/settings.json`
- Devin CLI: `~/.config/devin/mcp_config.json`

The generated entry is equivalent to:

```json
{
  "mcpServers": {
    "lovemachine": {
      "command": "love",
      "args": ["serve"]
    }
  }
}
```

Use `love sync-mcp --dry-run` first. Existing server entries are preserved; Codex updates only the managed LoveMachine block.

## One remote entry for every AI (`love gateway`)

`love gateway serve --config love.json` serves the same tools over streamable HTTP at `/mcp`, plus a small JSON API at `/api` for apps that can build a connector from an API but cannot speak MCP. It always listens on loopback; put `tailscale serve` (private to your tailnet), `tailscale funnel`, or another tunnel in front of it. Opening it to the internet is a publishing decision, so make it deliberately.

Two ways to authenticate, use either or both:

- `gateway.token` (`env:NAME`, at least 32 characters): a fixed bearer token for clients that can send a header (Kiro, Devin, Manus, Muse Code, Claude Code).
- `gateway.owner_passphrase` (`env:NAME`, at least 12 characters) with an https `gateway.public_url`: a minimal single-owner OAuth 2.1 server (dynamic client registration, PKCE S256, rotating refresh tokens) for clients that take only a URL (Claude custom connectors, ChatGPT custom MCP). Approving a client means typing the passphrase on the consent page; five wrong tries lock it for 15 minutes.

Extra tools on the gateway:

- `love_enter` — call first: how to work here (`AGENTS.md`), core/now memory, and the latest handoffs
- `love_handoff` — leave one line before the conversation ends (what was done, what is next) in `handoffs.md`
- `love_think` — hand a hard question to a stronger back model (`gateway.think_command`, an absolute path that reads the question on stdin and prints the answer); for light personal agents that cannot raise their own reasoning effort
- `love_dev` / `love_job` — queue development work instead of doing it yourself, and read the result
- `love_work_next` / `love_work_done` — any agent that has its own VM or terminal can take queued work and return the result

Run the gateway on a machine that is always on, and let a stronger machine help only while it is up. With no `think_command`, `love_think` queues the question; `love gateway worker --url URL --think-command PATH` (token in `LOVE_GATEWAY_TOKEN`) takes those jobs one at a time and answers them on its own machine. The worker only talks https, or http on loopback such as an ssh tunnel, so the token never crosses a network in the clear. Agents with a VM can also take think jobs with `love_work_next` and `kind: "think"`.

Remote callers cannot point memory tools at another repository and get no commander or admin worklog scope. `love gateway card --memory-repo DIR` prints the same entry text for apps with no MCP at all.

```json
{
  "state_dir": "/home/me/.local/state/lovemachine",
  "gateway": {
    "listen": "127.0.0.1:8420",
    "public_url": "https://my-machine.example.ts.net",
    "memory_repo": "/home/me/agent-memory",
    "token": "env:LOVE_GATEWAY_TOKEN",
    "owner_passphrase": "env:LOVE_OWNER_PASSPHRASE",
    "think_command": "/home/me/.local/bin/love-think"
  }
}
```

## Session-start hook

Claude-compatible SessionStart hook JSON is available:

```sh
love memory hook --repo ~/agent-memory
```

Configure your client to run that command at session start if you want core/now memory injected automatically. The hook only reads files; it does not pull, write, or modify the repository.

## Security model

- Local-first; no credentials are required for the stdio server.
- Do not expose `love serve` directly to a network. Use `love gateway` (bearer token or single-owner OAuth, loopback listen) behind a tunnel, or the localhost `memory-facade`.
- Gateway jobs are data written by other AIs. Workers must follow the owner's own rules for money, sign-ins, publishing, and production, not the job text.
- Memory append rejects content detected as secrets or PII, rejects path escape outside the memory repository, and refuses symlinked/non-regular memory files.
- Worklog raw notes are scanned before storage; quarantined/injection-like content is not treated as instructions.
- Append-only triggers and hash chains are tamper evidence, not a complete defense against an attacker who can rewrite the whole database and anchors.
- Named locks are supported on Linux, macOS, and common BSDs. Other platforms compile but report lock support as unavailable; memory append still uses an in-process guard there but cannot coordinate other processes.

## Release process for v0.1.0

1. Confirm `go vet ./...` and `go test -race -count=1 ./...` are green.
2. Confirm the secret scan and clean-history checklist pass.
3. Tag the clean public history: `git tag -a v0.1.0 -m "LoveMachine v0.1.0"`.
4. Push only after owner review: `git push origin v0.1.0` and the public branch.
5. The tag-triggered release workflow builds Linux, macOS, and Windows binaries and attaches them with `SHA256SUMS`.

## Contributing and license

See [CONTRIBUTING.md](CONTRIBUTING.md). LoveMachine is MIT licensed; see [LICENSE](LICENSE). Japanese documentation is in [README.ja.md](README.ja.md).
