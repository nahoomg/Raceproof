# Progress log

Append one entry per session, newest at the bottom. Keep each entry short and factual.

## Template

### YYYY-MM-DD — Phase N: title — session K
- **Done:** what was completed, with commit hashes.
- **Verification:** commands run, and whether they passed.
- **Decisions and why:** anything decided that isn't already in SPEC or an ADR.
- **Deviations from the spec:** what differs, and why.
- **Open issues:** bugs, risks or questions for the human.
- **Quota:** whether the session ended because of Claude plan limits.
- **Exact next step:** the first thing the next session should do.

## Log

### 2026-12-14 — Phases 0–4 — session 1
One session ran Phases 0 to 4 in a row at the human's request ("continue and don't stop until you finish"). That breaks the one-phase-per-session rule; see Deviations.

- **Done:**
  - Phase 0: c005254, 4421fc8, 8c56d31, c2c30ae, 83147a4, efd13c7.
  - Phase 1: e91e70c, 67851f6, b966487.
  - Phase 2: 6e3a519, e72145a.
  - Phase 3: 035a580, 11ddde7, 87877df, bbef454.
  - Phase 4: 8fd43b1, f779b58, 3733bb6.
- **Prerequisites:**
  - go 1.27.4 (through `GOTOOLCHAIN`; the image ships 1.24.7).
  - golangci-lint 2.16.0.
  - Docker 29.9.3; `make db` runs postgres:19.
  - Postgres 16 binaries for `pgtemp.Temporary`.
  - `gh` works with REST only.
- **Verification:**
  - `make check` exits 0 after every phase, with no database test skipped (`RACEPROOF_REQUIRE_DB=1`).
  - CI passed on PG 16–19 for Phase 0. Later pushes weren't watched.
  - The AC1 tests also pass as the non-root `postgres` user with `RACEPROOF_REQUIRE_TEMP_CLUSTER=1`, which covers the trust-auth test (`initdb` refuses root).
  - Fuzzers: FuzzNormalize for 90 s and FuzzReadMessage for 40 s found nothing.
  - `trace --config testdata/testbed.toml` prints the seven §12.2 traces (5, 5, 5, 4, 3, 4, 4 statements).
  - `check --config testdata/testbed.toml` prints exactly the §12.2 results (four races, three no race found) and exits 1 in about 8 s.
  - `pgrep -f __testbed` finds nothing afterwards.
- **Decisions and why:**
  - Exit codes:
    - An interrupt (SIGINT or SIGTERM) exits 3 with "interrupted; the app was stopped and the database restored".
    - Every check result exits 1 on a race. `--fail-on` comes in Phase 5.
  - Lock holders for AC4.6 come from `pg_locks` on the reset's tables, including their partitions. `pg_blocking_pids(pg_backend_pid())` is empty after the lock wait has already timed out.
  - Pipelining detection marks `pipelined` whenever the held connection has sent another Sync, or started a new command, before the hold's ReadyForQuery. This is broader than "before ReadyForQuery arrives" and catches both batch and sync-per-query pipelines (AC1.8).
  - pgx's simple protocol inlines values with padding (`VALUES ( 'GIFT50' , '5000' )`). The fingerprint keeps the spaces: `VALUES ( ? , ? )`.
  - The interleaving timeline carries `hold`, `lock-wait`, `release` and `response` markers.
- **Deviations from the spec:**
  - Branches and PRs:
    - All work is on `claude/magical-curie-q1htum` instead of `phase-N-*` branches. The environment allows only that branch (SPEC §11 decision 7).
    - No PRs, merge settings or branch protection. Those are the human's steps.
  - Commits:
    - Phases 1, 2 and 4 combine some of their planned commits, where the code shares files.
    - Commit 6e3a519 failed lint (the exit code was hidden by a pipe). e72145a fixed it.
  - Lint:
    - `.golangci.yml` adds the `std-error-handling` exclusion preset, and G101 is excluded in tests.
    - The testbed shop carries three lint suppressions (`noctx`, `gosec` on the shutdown goroutine, G202 on the constant table name), each with its reason.
  - `TestAC5_6_TwoRunsSameJSON` compares the in-memory results (endpoints, statements, holds, statuses, runs, diffs) until the JSON report lands in Phase 5. `TestE2E_Testbed` compares the text summaries for the same reason.
  - `TestAC1_3_TrustPassesThrough` skips as root.
- **Open issues:**
  - None blocking.
  - The `1 rows` plural in the AC9.4 notice follows the spec's text literally.
- **Quota:** not limited.
- **Exact next step:** Phase 5: `sqltext.Tables` and `HasLockingClause`, then hints H1–H4.

### 2026-12-14 — Phase 5: reports, fix hints, replay and exit codes — session 1 (continued)
- **Done:** d0c7aa9 (hints), 8019267 (report and redaction), 22a0fdf (cli: replay, `--fail-on`, `--json`, `--write`, `last.json`).
- **Verification:**
  - `make check` exits 0.
  - `check --config testdata/testbed.toml --write markdown=…` exits 1, and the file's first line is `<!-- raceproof-report -->`.
  - `replay redeem-naive@2` prints the timeline with the hold after the SELECT, statuses 200 and 200, and `public.orders: 1 row → 2 rows`, then exits 1.
  - The §12.2 hints are H1, H1, H3+H1 and H2.
- **Decisions and why:**
  - Hints are computed per race interleaving. The endpoint's `hints` are its first race's. Holds 3 and 4 of `redeem-naive` get H4, because their hold statement isn't a SELECT. That is what §6.8 says literally.
  - The H1 text fills `<table>` and `<column>` from the held request's first UPDATE on a table the SELECT read.
  - JSON additions:
    - `statements_2` for a `with` pair.
    - Each diff has `changed_rows`, plus `added`/`removed` rows only with `--show-values`.
    - Timeline markers: `hold`, `lock-wait`, `release` and `response`.
  - `replay` parses the ID itself. `last.json` is only checked for the ID: a missing file or ID prints a note on stderr and the replay runs anyway. An unknown endpoint exits 2.
  - The database password is scrubbed from every output as `****`.
- **Deviations from the spec:**
  - The redaction commit is folded into the report commit, because it touches the same renderers.
  - AC5.6 and the E2E comparison treat the order of timeline events after the release as timing: both requests run at once from then on, and the order of a lock-waiting UPDATE and the other request's commit varied between runs. Events up to the release are compared in order.
- **Open issues:** none.
- **Quota:** not limited.
- **Exact next step:** Phase 6: `internal/demo` and `raceproof demo`.

### 2026-12-14 — Phase 6: `raceproof demo` and the README — session 1 (continued)
- **Done:**
  - Commits: pgtemp `NewDatabase`, `internal/demo` with `cli demo`, and the README (see `git log`).
  - The human step (picking three campaign apps) is still open.
- **Verification:**
  - `make check` exits 0.
  - `raceproof demo --db postgres://postgres:postgres@127.0.0.1:55432/postgres` prints the §12.2 report and exits 0 in 8.5 s.
  - As the non-root `postgres` user, `raceproof demo` with no `--db` started a temporary PG 16 cluster, matched §12.2, exited 0 in 9.2 s, and left no `/tmp/raceproof-*` directory.
  - As root, it exits 3 with the Docker help of §4.7.
- **Decisions and why:**
  - The demo config sets `RACEPROOF_TESTBED_ADDR` alongside `__testbed --addr`. A test binary standing in for raceproof then serves the shop too (CLAUDE.md's re-exec rule), and the real binary ignores it.
  - With `--keep`, where the database and cluster are kept goes to stderr, so `--json` stdout stays pure.
  - `pgtemp.BinGlob` is a variable, so `TestAC8_2` can hide `/usr/lib/postgresql/*/bin` as well as empty PATH.
- **Deviations from the spec:**
  - The demo doesn't print the AC9.4 truncation notice, because the database is its own fresh one.
  - The README's GIF is a placeholder until Phase 8.
- **Open issues:** human step: choose the campaign apps (SPEC §9.3).
- **Quota:** not limited.
- **Exact next step:** Phase 7: `action.yml`, `action/run.sh`, `action/comment.sh`, `action-test.yml`, `.goreleaser.yaml` and `release.yml`.

### 2026-12-14 — Phase 7: the GitHub Action and release config — session 1 (continued)
- **Done:**
  - 63d7c27: Windows build fix.
  - 0d5fcd5, 2b360ad: the action, `run.sh`, `comment.sh` and their tests.
  - fecad3d: `action-test.yml`.
  - e3b6e84: GoReleaser config, `release.yml`, and a `goreleaser` CI job.
  - The CHANGELOG's Unreleased section is drafted.
- **Verification:**
  - `make check` exits 0. The action scripts are tested with a fake `gh` and a fake binary (AC10.1 locally, AC10.2, AC10.3).
  - `goreleaser check` passes. `goreleaser release --snapshot --clean` builds 6 archives and `checksums.txt`.
  - GitHub, on e3b6e84: lint, tests on PG 16–19 and goreleaser passed. `action-test` showed the action working (step outcome failure, `verdict=race`), but the workflow's last assertion failed: it grepped a later step's own `$GITHUB_STEP_SUMMARY`, which starts empty. fb99cf1 fixed the assertion.
  - GitHub, on fb99cf1: every check is green, `action-test` included (AC10.1).
- **Decisions and why:**
  - The snapshot build showed that Windows didn't compile (Setpgid and `syscall.Kill`). Process-group code is now behind build tags. On Windows only the app's own process is stopped, so AC2.3 holds on Linux and macOS only. The README says so.
  - `run.sh` always exits 0 and passes raceproof's exit code through an output, so the comment step can run before the final step exits with that code.
  - `comment.sh` finds the bot comment that starts with the marker in one `gh api --jq` call per page. Any write failure is a warning; a 403 gets the read-only-token message.
  - `action-test` also runs on pushes to `claude/**`, because no PR exists yet.
  - The `goreleaser` CI job is added to the required `ci` job.
- **Deviations from the spec:**
  - The two action commits split along the files: the guard is in `run.sh`, which is in the first commit.
  - The action tests run the scripts through `app.RunCommand`, so no new package uses `os/exec`.
- **Open issues:**
  - Human step: the playground repo and the manual check of §12.5 (AC10.4).
  - Phase 8 needs the three campaign apps chosen in Phase 6, which is a human step.
- **Quota:** not limited.
- **Exact next step:** the human steps of Phases 6–8: the playground check (AC10.4), choosing the campaign apps, then Phase 8.
