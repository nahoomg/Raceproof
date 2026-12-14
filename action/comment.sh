#!/usr/bin/env bash
# Posts the Markdown report as a pull request comment, or updates the
# earlier one, found by its first line (SPEC §4.6 step 5). A token that
# can't write (pull requests from forks) gets a warning, not a failure.
set -uo pipefail

marker='<!-- raceproof-report -->'
md="${RUNNER_TEMP:-/tmp}/raceproof.md"

if [[ "${RP_EVENT:-}" != "pull_request" || -z "${RP_PR:-}" ]]; then
  echo "raceproof: not a pull_request event; no comment"
  exit 0
fi
if [[ ! -f "$md" ]]; then
  echo "::warning::raceproof wrote no report, so there is no comment to post."
  exit 0
fi
repo="${GITHUB_REPOSITORY:?}"

warn() {
  if grep -qE '403|Resource not accessible' <<<"$1"; then
    echo "::warning::raceproof couldn't comment: the token is read-only (a pull request from a fork?). The report is in the job summary."
  else
    echo "::warning::raceproof couldn't comment: $1"
  fi
  exit 0
}

# Each page prints "<number of comments> <id of our comment, or nothing>".
query=".[] | select(.user.type == \"Bot\") | select(.body | startswith(\"$marker\")) | .id"
existing=""
page=1
while :; do
  if ! line="$(gh api "repos/$repo/issues/$RP_PR/comments?per_page=100&page=$page" \
    --jq "length as \$n | ([$query] | first // \"\") as \$id | \"\\(\$n) \\(\$id)\"" 2>&1)"; then
    warn "$line"
  fi
  read -r count id <<<"$line"
  if [[ -n "${id:-}" ]]; then
    existing="$id"
    break
  fi
  if ! [[ "$count" =~ ^[0-9]+$ ]] || ((count < 100)); then
    break
  fi
  page=$((page + 1))
done

if [[ -n "$existing" ]]; then
  result="$(gh api -X PATCH "repos/$repo/issues/comments/$existing" -F "body=@$md" --silent 2>&1)" || warn "$result"
  echo "raceproof: updated comment $existing"
else
  result="$(gh api -X POST "repos/$repo/issues/$RP_PR/comments" -F "body=@$md" --silent 2>&1)" || warn "$result"
  echo "raceproof: posted a comment"
fi
