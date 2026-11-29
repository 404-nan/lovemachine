# ADR 0002: Temporal and trust semantics

Status: accepted

## Context

Agents report facts after they happen, sometimes from untrusted sources. Readers must distinguish when the system learned something from when the fact was true in the world.

## Decision

- `ts` is the server-learned append time.
- `valid_from` is advisory world time supplied by the writer and is exposed on append output, digest, state, and note read surfaces.
- Top-level `valid_to` input is rejected. Later invalidation is represented by append-only supersede/redact events and derived by projections.
- Trust tier is assigned by the server, never by the client. External or derived untrusted content is tainted, and taint propagates through `derived_from`.
- Raw note bodies are data. Full reads wrap untrusted content and quarantined content requires elevated scope.

## Consequences

Readers can reason about freshness and provenance without mutation of historical rows. Writers cannot launder untrusted content into trusted facts by changing metadata.
