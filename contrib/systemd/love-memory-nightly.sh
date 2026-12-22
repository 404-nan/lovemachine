#!/usr/bin/env bash
# Nightly memory maintenance for one memory repository. No AI, no network, no push.
#   1) love memory doctor (layout, secrets, start budget, stale facts, big files)
#   2) love memory compact --merge (DRY=1, the default, only reports)
#   3) with DRY=0, commit any change on a dream/YYYY-MM-DD branch; the current
#      branch is never written, and an empty dream branch is deleted
#   4) refresh the recall index
set -euo pipefail
LOVE=${LOVE:-love}
REPO=${REPO:?set REPO to the memory repository}
STATE=${STATE:-${XDG_STATE_HOME:-$HOME/.local/state}/lovemachine}
DRY=${DRY:-1}
OLDER_THAN=${OLDER_THAN:-30}
mkdir -p "$STATE"
LOG="$STATE/nightly-$(date +%F).log"
cd "$REPO"
{
  echo "# $(date -Is) nightly (dry=$DRY)"
  "$LOVE" memory doctor --repo "$REPO" || echo "doctor: needs attention"
  if [ "$DRY" = 1 ]; then
    "$LOVE" memory compact --repo "$REPO" --merge --older-than "$OLDER_THAN" --dry-run
  else
    if ! git diff --quiet || ! git diff --cached --quiet; then
      echo "working tree has changes; not writing tonight"
    else
      BR="dream/$(date +%F)"
      BASE=$(git rev-parse --abbrev-ref HEAD)
      git switch -q -c "$BR"
      "$LOVE" memory compact --repo "$REPO" --merge --older-than "$OLDER_THAN"
      CHANGED=0
      if ! git diff --quiet; then
        git add -A && git commit -q -m "dream: nightly compact $(date +%F)" && CHANGED=1 && echo "commit: $BR"
      fi
      git switch -q "$BASE"
      [ "$CHANGED" = 1 ] || { git branch -q -D "$BR"; echo "no changes"; }
    fi
  fi
  "$LOVE" memory index --repo "$REPO"
} >>"$LOG" 2>&1
