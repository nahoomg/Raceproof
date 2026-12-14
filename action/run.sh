#!/usr/bin/env bash
# The raceproof Action's logic (SPEC §4.6). "guard" refuses
# pull_request_target; "run" builds raceproof from the action's checkout,
# runs check, writes the job summary and sets the verdict and exit-code
# outputs. "run" always exits 0, so the comment step still runs; the last
# step of action.yml exits with raceproof's code.
set -euo pipefail

action_dir="${GITHUB_ACTION_PATH:-$(cd "$(dirname "$0")/.." && pwd)}"
tmp="${RUNNER_TEMP:-$(mktemp -d)}"
out="${GITHUB_OUTPUT:-/dev/null}"

guard() {
  if [[ "${RP_EVENT:-}" == "pull_request_target" ]]; then
    echo "::error::raceproof refuses pull_request_target: the job would run the pull request's code with write access. Use pull_request instead."
    exit 2
  fi
}

run() {
  local bin="$tmp/raceproof"
  if [[ -n "${RP_BINARY:-}" ]]; then
    bin="$RP_BINARY" # tests use a prebuilt binary
  else
    (cd "$action_dir" && go build -trimpath -o "$bin" ./cmd/raceproof)
  fi
  local json="$tmp/raceproof.json" md="$tmp/raceproof.md"
  rm -f "$json" "$md"
  local extra=()
  if [[ -n "${RP_ARGS:-}" ]]; then
    read -r -a extra <<<"$RP_ARGS"
  fi
  local code=0
  "$bin" check --config "${RP_CONFIG:-raceproof.toml}" --fail-on "${RP_FAIL_ON:-race}" \
    --write "json=$json" --write "markdown=$md" "${extra[@]}" || code=$?

  if [[ -f "$md" && -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    cat "$md" >>"$GITHUB_STEP_SUMMARY"
  fi
  local verdict=error
  if [[ -f "$json" ]]; then
    # The report's top-level verdict is the only key at two spaces of indent.
    verdict="$(sed -n 's/^  "verdict": "\([a-z-]*\)",$/\1/p' "$json")"
    verdict="${verdict:-error}"
  fi
  echo "verdict=$verdict" >>"$out"
  echo "exit-code=$code" >>"$out"
  echo "raceproof: verdict=$verdict, exit code $code"
}

case "${1:-}" in
  guard) guard ;;
  run) run ;;
  *)
    echo "usage: run.sh guard|run" >&2
    exit 2
    ;;
esac
