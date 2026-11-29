# ADR 0001: Worklog provenance and hash chain

Status: accepted

## Context

Multiple agents may write operational notes and task events. Operators need tamper-evident history without treating operational logs as canonical truth.

## Decision

- Worklog events are append-only. Database triggers reject update and delete.
- Every event carries a canonical payload hash and a chain hash linking the previous event.
- Schema version 2 includes server-assigned trust, temporal fields, body digests, and scanner version in the provenance envelope.
- Raw note objects are bound to events by object hash and body digest.
- Projections are rebuildable derived state and may be discarded; raw events are the evidence.
- Database-local anchors are development-time tamper evidence only. Before multi-machine or externally replicated use, add an external anchor, signature, or transparency-log equivalent.

## Consequences

The design detects row replacement, ordering changes, middle insertion, tail deletion, and raw artifact substitution when the verification anchor itself is not forged. It does not protect against an attacker who can rewrite the entire database and all anchors.
