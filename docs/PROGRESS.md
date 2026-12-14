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
