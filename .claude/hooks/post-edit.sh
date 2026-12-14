#!/usr/bin/env bash
# PostToolUse hook for Edit and Write. Formats an edited Go file with gofmt
# (which also catches syntax errors), checks shell scripts with `bash -n`, and
# checks that JSON and TOML parse. Files under testdata/ are never touched.
# Exit 2 shows the problems to Claude; exit 0 reports nothing.
set -euo pipefail

command -v python3 >/dev/null 2>&1 || exit 0
file="$(python3 -c 'import json, sys; print((json.load(sys.stdin).get("tool_input") or {}).get("file_path", ""))' 2>/dev/null || true)"

root="${CLAUDE_PROJECT_DIR:-$(pwd)}"
[[ -n "$file" && -f "$file" ]] || exit 0
[[ "$file" == "$root"/* ]] || exit 0
[[ "$file" != */testdata/* ]] || exit 0
cd "$root"

case "$file" in
  *.go)
    if ! out="$(gofmt -s -w "$file" 2>&1)"; then
      printf 'gofmt failed on %s:\n%s\n' "$file" "$(printf '%s\n' "$out" | tail -n 40)" >&2
      exit 2
    fi
    ;;
  *.sh)
    if ! out="$(bash -n "$file" 2>&1)"; then
      printf 'bash -n found a syntax error in %s:\n%s\n' "$file" "$out" >&2
      exit 2
    fi
    ;;
  *.json)
    if ! out="$(python3 -m json.tool "$file" 2>&1 >/dev/null)"; then
      printf '%s is not valid JSON:\n%s\n' "$file" "$out" >&2
      exit 2
    fi
    ;;
  *.toml)
    if ! out="$(python3 -c 'import sys, tomllib; tomllib.load(open(sys.argv[1], "rb"))' "$file" 2>&1)"; then
      printf '%s is not valid TOML:\n%s\n' "$file" "$out" >&2
      exit 2
    fi
    ;;
esac
exit 0
