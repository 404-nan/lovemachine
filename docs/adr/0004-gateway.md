# ADR 0004: One remote entry for every AI

Status: accepted

## Context

The owner uses many agents: Claude (app and Claude Code), Kiro, Devin, and personal agents such as Muse, Cue, and dots. Each should reach the same memory, rules, and work queue by adding one MCP server. The clients differ:

- Claude custom connectors take a URL and authenticate with OAuth or nothing; fixed headers are a limited beta.
- Kiro, Devin, Manus, and Muse Code take a URL plus headers (and OAuth).
- Some personal agents cannot raise their own reasoning effort, and some have a VM where a CLI can run.

## Decision

- `love gateway serve` serves the stdio tool set over streamable HTTP, listening on loopback only. Exposure is a separate, explicit step (tailnet-only `tailscale serve`, or a public tunnel).
- Authentication is a fixed bearer token, a built-in single-owner OAuth 2.1 server (DCR, PKCE S256, rotating refresh tokens, passphrase consent with lockout), or both. A gateway with neither refuses to start. Only token hashes are stored.
- Remote principals get `read` and `worklog_write` only, and memory tools are locked to the configured repository.
- New tools: `love_enter` (entry text), `love_handoff` (one line per conversation in `handoffs.md`), `love_think` (a configured back-model command, async with optional wait), `love_dev` / `love_job` (a file-backed queue), and `love_work_next` / `love_work_done` (any agent with a VM or terminal can act as a worker). Request and result text is scanned for secrets.
- A small JSON API mirrors the new tools for apps that build connectors from HTTP APIs.

- Addendum: the always-on host may be weak. With no `think_command`, think jobs are queued like dev jobs, and `love gateway worker` on a stronger machine takes them (`/api/work/next`, `/api/work/done`, `kind: "think"`) while that machine is up. Taken think jobs become takeable again after 30 minutes.
- Addendum: routing and lease fencing for dev jobs. `/api/dev` and `/api/work/next` (and `love_dev`, `love_work_next`) accept optional `assignee: "hermes"` together with `hermes_patrol: true`; both or neither, and every other combination (including routed `kind: "think"`) is rejected. The claim filter runs inside the store lock: routed takers see only routed jobs, default takers only default jobs, and a record with half the routing set is claimable by no one. Each take of a routed job mints a random `lease_token`, returned only in the take response and stored in the job file, never in `/api/job`, listings, or the completion response (`Job.LeaseToken` is `json:"-"`; `jobRecord` persists it). `/api/work/done` requires the current token for routed jobs and refuses completion once 6 hours have passed since the take (the lease is dead at exactly 6h, and the job can be taken again then); a re-take replaces the token, so an old token fails even for the same worker. Default jobs keep their previous behavior, including reclaim only after more than 6 hours. This only routes and fences claims; nothing is executed or dispatched by the gateway.
- Addendum: Host check on `/mcp`. The MCP Go SDK (v1.8.0+) refuses, with 403, a request that arrives on a loopback address with a non-loopback `Host` (DNS rebinding protection). Our tunnels connect to loopback and keep the public `Host`, so remote MCP broke. The gateway keeps the same check but allows the host of `gateway.public_url` and the explicit `gateway.allowed_hosts` entries (`name` or `name:port`, no wildcards). With neither set, the SDK default (localhost only) is used unchanged. Authentication runs before the Host check.

## Consequences

- Routing is a selector, not worker authentication. Authorization for routed take and completion is now a dedicated bearer; see ADR 0006, which supersedes the earlier statement that any shared-bearer client can use the Hermes selector. Before rolling back to a Gateway that predates routing, or to one that predates ADR 0006, stop the Hermes consumer and drain or isolate routed jobs; those binaries would let the shared key take them, or treat them as generic.

One process holds the OAuth state, the job queue, and the worklog, so the gateway runs on one machine. Job text is written by other agents and is data: workers apply the owner's own rules, not the request, for money, sign-ins, publishing, and production. Think jobs run whatever `think_command` points at; keep that command tool-less.
