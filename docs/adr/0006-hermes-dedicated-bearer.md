# ADR 0006: A dedicated bearer for Hermes-routed jobs

Status: accepted

## Context

ADR 0004 added routing (`assignee: "hermes"` with `hermes_patrol: true`) and lease fencing for dev jobs. It stated that routing is a selector, not worker authentication: any client holding the shared Gateway bearer, or an OAuth approval, could send the selector, take a routed job, and complete it. Marked jobs are the ones a patrolling worker should alone act on, so a selector that anyone can send does not protect them. The worker names that guard leases (`token/<name>`) come from the transport, but a shared-bearer client already owns that namespace.

## Decision

- New optional `gateway.hermes_token`. Config accepts only an `env:NAME` reference (literal values, empty and unset variables are refused when `love gateway serve` starts), at least 32 characters. `New` trims leading and trailing whitespace from the key before any check (the bearer parser splits on whitespace, so an untrimmed key could start but never authenticate), then refuses an empty key, one containing whitespace, or one under 32 characters; the shared token and passphrase are compared both as written and trimmed. Refusals never print the key; the shared token comparison is unchanged. `config.Load` leaves the reference unresolved, so other consumers of the same config (`love memory-facade`) do not need the variable and do not fail without it; other `env:` references keep resolving in `Load`. `New` refuses a key equal to `gateway.token` or `gateway.owner_passphrase`, so the shared credential cannot double as the dedicated one. Startup still requires a shared token or OAuth; the Hermes key is additive.
- The bearer verifier maps the dedicated key to the principal `hermes` (constant-time compare, as for the shared token). Shared stays `token`, OAuth stays `oauth:<client>`; neither can produce `hermes`. Authorization uses this verified principal only, never the caller's worker string or request fields.
- Job store, inside its lock and on the loaded job:
  - `TakeNext`: a routed take (valid selector) needs the Hermes principal; the Hermes principal may only make routed takes. Malformed selectors are still 400 first.
  - `Finish`: a routed job can be finished only by the Hermes principal, regardless of worker name or knowing a live lease. Hermes cannot finish generic jobs, and a partially marked job cannot be finished by anyone. The existing checks (taken status, worker equality, current `lease_token`, exact 6h expiry) then apply unchanged.
  - Refusals return `errForbidden` (REST 403, MCP tool error) before any write.
- With no key configured there is no Hermes principal, so routed take and completion fail closed for everyone. Submitting marked jobs and listing/reading them stays available to shared and OAuth principals, as does taking and finishing generic jobs.
- Least privilege for the Hermes principal: `/mcp` selects, per verified principal, a separate MCP server exposing only `love_work_next` and `love_work_done` (same handlers; the SDK ties a session to its creating user ID). `/api` permits it only `/work/next` and `/work/done`; everything else is 403. No access to memory, worklog, submission, `love_job`, or generic jobs.
- Hermes jobs are recorded with worker `hermes/<name>`. Leases taken before this change are owned by shared or OAuth principals; they cannot be completed under those credentials or under the new name and become takeable by Hermes at exactly 6 hours.

## Consequences

- Routing fields remain selectors; the credential is the authorization. Anyone holding the Hermes key is one principal (no per-worker identity).
- Operations: generate the key into the service's secret store, never into config, chat, or the memory repository; rotate by replacing it on the gateway and worker and restarting; old leases remain fenced by `lease_token` and expire after 6 hours.
- Rollback: do not roll back to a Gateway that accepts the shared key for routed jobs (any version before this ADR) while routed jobs or leases exist. Stop the Hermes consumer and isolate or drain routed job state first.
- Changing the shared-bearer behavior for routed jobs is a public contract change for `love_work_next`, `love_work_done`, `/api/work/next` and `/api/work/done`; their descriptions and the READMEs were updated.
