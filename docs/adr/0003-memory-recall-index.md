# ADR 0003: Recall memory lines instead of reading whole files

Status: accepted

## Context

Agents that read `core.md`, `now.md`, and whole topic files on every turn spend most of their context on lines that do not bear on the question. The existing `memory_search` is an AND of lower-case words, so a natural-language question (especially Japanese, which has no spaces) usually returns nothing.

## Decision

- Markdown stays the source of truth. The recall index is a rebuildable SQLite cache stored outside the memory repository (user cache directory by default), refreshed per file by size and modification time, so it is never committed.
- Every line is indexed twice: SQLite FTS5 `trigram` over the raw text, and FTS5 `unicode61` over Japanese content-word base forms from kagome (pure Go, IPA dictionary embedded; no network or paid service).
- `love memory recall` and the MCP tool `memory_recall` fuse both rankings with reciprocal rank fusion, move newer dated lines slightly forward, and return lines until a character budget is used. Every hit names its file and line.
- `not_found` is reported when nothing matches. An optional `--min-coverage` / `MinCoverage` floor drops weakly related lines; it is off by default until it is calibrated.
- Recall is read-only. It does not decide which of two conflicting lines is current; superseding stays an explicit write.

## Consequences

The `love` binary grows by roughly 12 MB for the dictionary. A first recall in a process loads the dictionary (under a second); a long-running `love serve` pays this once. Ranking cannot fix an older line outranking a newer one for the same fact; that needs explicit supersede semantics on memory lines.
