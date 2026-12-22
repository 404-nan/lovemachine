# LoveMachine

**LoveMachine is the foundation for AI teams that first understand a person's real goal and finish the work without consuming that person's time.**

![LoveMachine quickstart demo](docs/demo.gif)

**Status:** v0.2.0 candidate (v0.1.0 is tagged). The current release is a small local-first memory, worklog, and coordination foundation. It is security-tested but not production-hardened, and the CLI/MCP contracts may still change before v1.0.

## What exists today

- **Portable shared memory** — short `core.md` / `now.md` / topic files that agents read first, plus standardized one-line memory entries
- **Append-only worklog** — tamper-evident operational events with trust, provenance, hash-chain verification, and untrusted-data handling
- **Secret/injection scanning** — known credential formats, high-entropy tokens, common obfuscations, PII hints, and instruction-like content are checked before storage
- **Coordination claims** — local named locks and read/write path claims that reduce overlapping agent work
- **MCP + CLI** — one local `love` binary for Claude Code, Codex, Gemini CLI, Devin CLI, Kiro CLI, OpenCode, Qwen Code, Cursor, Windsurf, Amazon Q, and shell scripts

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

#    ...or run every health check at once: layout, secrets, the 14,000-byte
#    core+now start budget, stale wording in facts.md, oversized top-level files
love memory doctor --repo ~/agent-memory [--json] [--fix]

# 5. Recall only the lines a question needs (index refreshes itself)
love memory recall --repo ~/agent-memory --budget 1000 "what did we decide about memory?"

#    Ranked keyword search: no index, no dictionary, Japanese-aware
love memory search --repo ~/agent-memory "サーバー 再起動" [--limit 10] [--json] [--fuzzy | --exact]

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
- `memory_recall` — the memory lines most relevant to a question, within a character budget (Japanese-aware; see ADR 0003)
- `memory_list` / `memory_read` — browse topic files
- `memory_search` — ranked line search (see below); `fuzzy: true` adds close lines, `exact: true` keeps the plain substring search
- `git_claim` / `git_release` — local path-scope coordination claims

The worklog keeps raw notes append-only, scans secrets and prompt-injection patterns before storage, redacts medium-confidence secrets, rejects high-confidence secrets, wraps untrusted full reads, and verifies hash-chain provenance.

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

and, only when the client's config directory already exists:

- Kiro CLI: `~/.kiro/settings/mcp.json`
- OpenCode: `~/.config/opencode/opencode.json` (or `opencode.jsonc` when that is the only one; `mcp.servers.<name>`, `type: local`)
- Qwen Code: `~/.qwen/settings.json`
- Cursor: `~/.cursor/mcp.json`
- Windsurf: `~/.codeium/windsurf/mcp_config.json`
- Amazon Q Developer CLI: `~/.aws/amazonq/mcp.json`

`--only kiro,opencode` limits the run to the named clients (and writes them even if their directory is missing).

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

Use `love sync-mcp --dry-run` first. Safety rules:

- Other servers and other top-level keys are kept. In the `lovemachine` entry only `command`/`args` (OpenCode: `type`/`command`) are set; your `env`, `disabled`, `autoApprove`, `timeout` and similar keys stay.
- When the existing entry was a remote one, its remote-only keys (`url`, `httpUrl`, `serverUrl`, `headers`, `oauth`, `authProviderType`, `transport`, and a `type` other than `stdio`) are removed so the entry is not half remote, half local. For OpenCode, whose schema allows no extra keys, only the keys its local-server schema lists are kept (`mcp.servers`: `cwd`, `environment`, `disabled`, `codemode`, `timeout`, `protocol`, `pool`; the older layout directly under `mcp`: `cwd`, `environment`, `enabled`, `timeout`).
- An entry that is already right is not rewritten (`unchanged ...`). The first write of an existing file leaves `<file>.bak-lovemachine`.
- Each file is read, changed and written under a per-file lock in the state directory, and re-read just before it is replaced: if anything else changed it meanwhile, it is left alone and the command exits 1 (run it again).
- Large numbers and `<>&` in your files are written back exactly.
- A file that is not valid JSON, a commented `opencode.jsonc`, a file with text (such as a comment) after its JSON object, or a Codex `[mcp_servers.lovemachine]` table written by hand is left alone and reported (`error ...` or `skip ...`); the other clients are still synced.
- Exit status: 1 when any config could not be read or written (invalid JSON, a changed file, a lock timeout), or when no requested config ended up synced, for example `--only opencode` with a commented `opencode.jsonc`. A run that synced at least one client and only skipped others exits 0 and prints the `skip` lines.
- Codex updates only the managed LoveMachine block. A server name with a dot is written quoted (`[mcp_servers."my.server"]`).

## Memory search (`memory_search`)

`memory_search` / `love memory search` ranks lines with BM25 over ASCII words and Japanese character bigrams, all in memory (no index file, no dictionary, no network). Before matching, text is folded so common variants meet: full-width ASCII ↔ half-width, half-width katakana (`ｻｰﾊﾞｰ`, with `ﾞ`/`ﾟ` joined) ↔ full-width, hiragana ↔ katakana, and `ー` is ignored (`サーバー` = `サーバ`).

- By default only lines that contain every query word (after folding) come back, as `exact` hits. Every line the pre-0.2 substring search returned is still returned, now best first.
- With `fuzzy: true` (`--fuzzy`), and only when no line is exact, lines sharing enough of the query (at least 40% of its terms; particle edges such as `の取` count 0.3) come back as `fuzzy`, e.g. `バックアップの取り方` finds `バックアップは毎晩取る`. Treat them as leads to read, not as evidence.
- Queries are limited to 1,000 characters (with `exact: true` too). All query words are looked for in one pass over each line, and a cancelled MCP call stops the search within about 64 KiB of text, even inside one very long line.
- File weight: `facts.md` 2.0 > `core.md` 1.7 > `now.md` 1.4 > other files 1.0; anything under `archive/` is halved. `love init` creates an empty `facts.md` for settled, dated facts, and `love memory doctor` checks it for wording that goes stale. Heading lines and lines under a matching heading get a small bonus; words inside the `[source: ...]` tag count a quarter.
- Hits keep `file`, `line`, `text` and add `score`, `match`, `heading`, and `snippet` (a window around the match, only for long lines).

As a rough guide, one query over a 20,000-line / 1.8 MB synthetic repository takes about 0.1 s on an ordinary 4-core laptop (`go test ./internal/memory -run TestSearchSpeed -v` prints it; the test fails above 0.4 s, or 4 s under `-race`). Files are read in parallel and nothing is kept between queries.

## One remote entry for every AI (`love gateway`)

`love gateway serve --config love.json` serves the same tools over streamable HTTP at `/mcp`, plus a small JSON API at `/api` for apps that can build a connector from an API but cannot speak MCP. It always listens on loopback; put `tailscale serve` (private to your tailnet), `tailscale funnel`, or another tunnel in front of it. Opening it to the internet is a publishing decision, so make it deliberately.

**Host check on `/mcp` (DNS rebinding protection).** A request that reaches the loopback listener with a `Host` other than `localhost` / a loopback IP is refused with 403, as the MCP Go SDK does by default. A tunnel or port forward that keeps the client's `Host` (cloudflared, socat, a plain TCP forward) needs that name allowed: the host of `gateway.public_url` is always allowed, and `gateway.allowed_hosts` adds more, each `"name"` (any port) or `"name:port"` (that port only), compared case-insensitively; schemes, paths, wildcards and whitespace are rejected at startup. With neither set, only localhost passes, as before. The bearer/OAuth check still runs first, so a request without a valid credential gets 401 whatever its `Host`. `/api` and `/healthz` are not Host-checked.

Two ways to authenticate, use either or both (an optional third credential, below, is only for Hermes-routed jobs and never replaces these two):

- `gateway.token` (`env:NAME`, at least 32 characters): a fixed bearer token for clients that can send a header (Kiro, Devin, Manus, Muse Code, Claude Code).
- `gateway.owner_passphrase` (`env:NAME`, at least 12 characters) with an https `gateway.public_url`: a minimal single-owner OAuth 2.1 server (dynamic client registration, PKCE S256, rotating refresh tokens) for clients that take only a URL (Claude custom connectors, ChatGPT custom MCP). Approving a client means typing the passphrase on the consent page; five wrong tries lock it for 15 minutes.

Extra tools on the gateway:

- `love_enter` — call first: how to work here (`AGENTS.md`), core/now memory, and the latest handoffs (default card up to 20000 bytes: core/now get 14000, AGENTS.md 3000; `max_bytes` clips the whole card, and when the limit is hit the `…（以下略）` marker is appended after it)
- `love_handoff` — leave one line before the conversation ends (what was done, what is next) in `handoffs.md`
- `love_think` — hand a hard question to a stronger back model (`gateway.think_command`, an absolute path that reads the question on stdin and prints the answer); for light personal agents that cannot raise their own reasoning effort
- `love_dev` / `love_job` — queue development work instead of doing it yourself, and read the result
- `love_work_next` / `love_work_done` — any agent that has its own VM or terminal can take queued work and return the result. Hermes-routed jobs (below) need the dedicated Hermes credential

Run the gateway on a machine that is always on, and let a stronger machine help only while it is up. With no `think_command`, `love_think` queues the question; `love gateway worker --url URL --think-command PATH` (token in `LOVE_GATEWAY_TOKEN`; this worker handles ordinary think jobs only, never routed ones) takes those jobs one at a time and answers them on its own machine. The worker only talks https, or http on loopback such as an ssh tunnel, so the token never crosses a network in the clear. Agents with a VM can also take think jobs with `love_work_next` and `kind: "think"`.

Routing a dev job to one worker (`/api/dev` and `/api/work/next`, and the MCP tools `love_dev` and `love_work_next`) takes two optional fields that must be sent together: `assignee: "hermes"` and `hermes_patrol: true`. Sending neither is the default and behaves as before. Any other combination (only one of them, `hermes_patrol: false` with an assignee, another or differently cased assignee, or `kind: "think"` on a routed take) is rejected with 400 and queues or takes nothing. Inside the job store's lock, a routed take claims only routed jobs and a default take claims only default jobs, so the two never cross. Routing only decides who may claim a job; the gateway never runs or dispatches anything.

Each take of a routed job returns a fresh `lease_token` next to the job (`{"job": {...}, "lease_token": "..."}`), and only there. It is never in `/api/job` (single or list), `love_job`, or the `work/done` response. `/api/work/done` (`love_work_done`) must send that token as `lease_token`. A routed lease lasts exactly 6 hours from the take: at that instant completion is refused and the job can be taken again, which issues a new token, so the old token no longer works even for the same worker name. Default jobs ignore `lease_token`, and their existing rule (taken again only after more than 6 hours) is unchanged.

**Who may take or finish a routed job.** The Hermes fields select a queue; they are not worker authentication. Authorization comes from the verified bearer. Only a holder of the dedicated Hermes bearer (`gateway.hermes_token`) can take, reclaim, or complete a Hermes-routed job, over both REST and MCP. The shared bearer and OAuth can still submit routed jobs (`love_dev`, `/api/dev`), see them in `love_job` / `/api/job`, and take and finish ordinary jobs exactly as before; for a routed take or completion they get HTTP 403 (a tool error over MCP) and nothing is written. The check runs inside the job store's lock on the loaded job, so it does not depend on the worker string or on knowing a live `lease_token`. With no `hermes_token` configured, routed take and completion fail closed for everyone; routed jobs simply wait.

The dedicated credential is least-privilege and worker-only. Over `/mcp` it gets a separate server with only `love_work_next` and `love_work_done` (no memory, worklog, `love_dev`, `love_job`, `love_enter`, handoff or think tools). Over `/api` it may call only `POST /api/work/next` and `POST /api/work/done` (403 elsewhere). It can take only routed jobs (a take without both routing fields is refused) and complete only routed jobs, and the lease rules above still apply. Its jobs are recorded with the worker name `hermes/<worker>`.

Operating the Hermes key:

- Config: `"hermes_token": "env:LOVE_HERMES_TOKEN"`. Only an `env:NAME` reference is accepted (`love gateway serve` refuses a literal value and an empty or unset variable at startup; other commands that read the same config, such as `love memory-facade`, never resolve it, so the key need only exist in the Gateway's environment); leading and trailing whitespace (for example a trailing newline from a secret file) is trimmed first, and clients send the trimmed key as the bearer; after trimming it must be at least 32 characters with no whitespace inside, and it must differ from `gateway.token` and `gateway.owner_passphrase` (also compared trimmed) or the gateway refuses to start, without printing the key. A shared token or OAuth is still required to start; the Hermes key alone is not enough.
- Issue: generate a long random value (for example `openssl rand -base64 36`) directly into the secret store or the environment file of the gateway service (mode 0600), and give the same value only to the Hermes worker. Do not paste it into chat, tickets, shell history, `love.json`, or the memory repository. The gateway never logs it; startup logs only whether one is configured.
- Rotate: generate a new value, update the gateway's environment and the worker's secret, restart the gateway, then confirm the old value gets 401. Rotation does not touch jobs. A routed lease taken under the old key stays valid until its 6-hour expiry and is still fenced by `lease_token` and by the `hermes/<worker>` name, so the worker that took it can finish it with the new key if it keeps the same name. Because the key is one shared secret, any holder is the same principal.
- In-flight routed leases from before this change were taken under a shared or OAuth identity. Those credentials can no longer complete them, and Hermes cannot complete them either because the worker name differs. They become takeable again at exactly 6 hours; the Hermes worker then takes them with a fresh lease. Drain or wait them out when switching over.
- Rollback: do not roll back to a Gateway version that accepts the shared key for routed jobs while routed jobs or leases exist. First stop the Hermes consumer and isolate or drain routed job state (`gateway-jobs/` records with `assignee: "hermes"`), then roll back. Rolling forward again later is safe.

Remote callers cannot point memory tools at another repository and get no commander or admin worklog scope. `love gateway card --memory-repo DIR` prints the same entry text for apps with no MCP at all.

```json
{
  "state_dir": "/home/me/.local/state/lovemachine",
  "gateway": {
    "listen": "127.0.0.1:8420",
    "public_url": "https://my-machine.example.ts.net",
    "allowed_hosts": ["100.64.0.10:8421"],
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

## Release process

1. Confirm `go vet ./...` and `go test -race -count=1 ./...` are green.
2. Confirm the secret scan and clean-history checklist pass.
3. Tag the clean public history, e.g. `git tag -a v0.2.0 -m "LoveMachine v0.2.0"`.
4. Push only after owner review: `git push origin v0.2.0` and the public branch.
5. The tag-triggered release workflow builds Linux, macOS, and Windows binaries and attaches them with `SHA256SUMS`.

## Contributing and license

See [CONTRIBUTING.md](CONTRIBUTING.md). LoveMachine is MIT licensed; see [LICENSE](LICENSE). Japanese documentation is in [README.ja.md](README.ja.md).
