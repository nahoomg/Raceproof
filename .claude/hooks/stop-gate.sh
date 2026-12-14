#!/usr/bin/env bash
# Stop hook. If code, config, docs or scripts changed since the last passing
# run, block the end of the turn while golangci-lint or the tests fail. The
# tests need the database from `make db`, and a missing database fails them
# (RACEPROOF_REQUIRE_DB=1). It gives up after 3 blocked attempts in a row, so
# the human can take over. The human (never Claude) can pause it by creating
# .claude/state/allow-red.
set -uo pipefail

root="${CLAUDE_PROJECT_DIR:-$(pwd)}"
cd "$root" || exit 0
[[ -f go.mod ]] || exit 0

state="$root/.claude/state"
mkdir -p "$state"
[[ -f "$state/allow-red" ]] && exit 0

session="$(python3 -c 'import json, sys; print(json.load(sys.stdin).get("session_id") or "default")' 2>/dev/null || echo default)"
session="${session//[^A-Za-z0-9_-]/_}"
pass="$state/stop-gate.pass"
counter="$state/stop-gate.$session"

if [[ -f "$pass" ]]; then
  changed="$(find . \( -path ./.git -o -path ./.claude -o -path ./bin -o -path ./dist -o -path ./.raceproof -o -path ./campaign/cache -o -path ./campaign/out \) -prune -o \
    \( -name '*.go' -o -name go.mod -o -name go.sum -o -name '*.sql' -o -name '*.toml' -o -name '*.json' -o -name '*.md' -o -name '*.sh' -o -name '*.yml' -o -name '*.yaml' -o -name '*.golden' -o -name Makefile \) -newer "$pass" -print -quit)"
  [[ -z "$changed" ]] && exit 0
fi

touch "$pass.next"
if out="$( { golangci-lint run && RACEPROOF_REQUIRE_DB=1 go test -race -count=1 ./... ; } 2>&1 )"; then
  mv -f "$pass.next" "$pass"
  rm -f "$counter"
  exit 0
fi
rm -f "$pass.next"

attempts=$(( $(cat "$counter" 2>/dev/null || echo 0) + 1 ))
if (( attempts >= 3 )); then
  rm -f "$counter"
  exit 0
fi
echo "$attempts" > "$counter"
printf 'golangci-lint or the tests failed (attempt %d of 3). If the tests say the database is missing, run `make db`. Fix this before finishing:\n%s\n' \
  "$attempts" "$(printf '%s\n' "$out" | tail -n 60)" >&2
exit 2
