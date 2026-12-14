# raceproof

raceproof is a Go CLI and a GitHub Action that proves race conditions in web APIs backed by Postgres. A wire-protocol proxy sits between the app and the database. For each configured endpoint, raceproof records the request's SQL statements, then replays two requests so that the second runs entirely inside the first one's gap after statement k, for every k. It compares the final database state with the one-at-a-time states, confirms any difference with reruns, and reports the interleaving, a replay command and a likely fix. Module `github.com/nahoomg/raceproof`, binary `raceproof`.

Docs, read by path (don't @-import them): spec `docs/SPEC.md`, phases `docs/PLAN.md`, session log `docs/PROGRESS.md`, decisions `docs/adr/`, background `docs/RESEARCH.md`, campaign results `docs/CAMPAIGN.md` (from Phase 8).

## Session protocol (every session)
1. Read `docs/PLAN.md` and `docs/PROGRESS.md` first, then the `docs/SPEC.md` sections the current phase cites.
2. Work only on the next unchecked phase. Never start the phase after it.
3. Before ending: tick finished tasks in `docs/PLAN.md`, append a `docs/PROGRESS.md` entry from its template, and commit both.
4. The `ship-phase` skill (`/ship-phase`) runs the whole loop for one phase.

## Commands
- Throwaway Postgres for tests: `make db` (Docker, port 55432), `make db-stop` to remove it.
- Build: `make build` (writes `bin/raceproof`). Run: `go run ./cmd/raceproof <command>` (SPEC §4.1). `raceproof demo` shows the magic moment.
- Before every commit: `make check` (golangci-lint, then every test with `-race`; database tests must not skip).
- All tests: `make test`. One test: `go test -race -run 'TestAC5_2' ./internal/explore/`
- Format: `make fmt`

## Architecture boundaries (what may import what)
- `cmd/raceproof` only calls `cli.Main(args, stdout, stderr)` and passes its return value to `os.Exit`. `internal/cli` is the only package that writes to stdout or stderr. Every other package returns data and errors, and logs through the `*slog.Logger` it's given.
- `internal/wire` owns every socket between the app and Postgres. No other package reads or writes protocol bytes.
- `internal/app` starts and stops the user's app and sends its HTTP requests. `internal/pgtemp` starts and stops a temporary Postgres for the demo and tests. No other package uses `os/exec`.
- `internal/dbstate` owns the admin connection: introspection, snapshots, reset, canonical state and lock queries. No other package sends SQL to the real database.
- `internal/sqltext` and `internal/hints` are pure: strings in, data out.
- `internal/explore` runs the experiments and owns verdicts. `internal/report` turns results into text, JSON and Markdown. `internal/config` parses `raceproof.toml`. `internal/testbed` is the demo shop.

## Rules that differ from defaults
- Runtime dependencies are `github.com/jackc/pgx/v5` and `github.com/BurntSushi/toml` only. Ask the human before adding any dependency, including test-only ones.
- The proxy forwards every byte unchanged. It reads messages to observe them; it never rewrites, drops or injects one, except the single byte `N` it sends in reply to SSLRequest and GSSENCRequest.
- A result comes only from comparing final database states (SPEC §6.5). Never conclude "no race" because the second request waited for a lock: the testbed's naive endpoint waits for a lock at holds 3 and 4 and still loses an update.
- Every reported race was reproduced in every confirmation run (AC5.3). Anything that doesn't repeat is `flaky`, not a race.
- Safety guards (SPEC §7) are never weakened to make a test or a demo pass: local databases only by default, a superuser check before the snapshot reset, the size guard, and the truncation notice.
- Report wording: never say "race-free", "safe", "proven safe", "verified" or "guaranteed". An endpoint without a finding says "no race found in N interleavings".
- stdout carries the command's result (text, or JSON with `--json`) and nothing else. Diagnostics go to stderr.
- Errors are typed (`*cli.ExitError` carries an exit code, SPEC §4.8). No `panic` outside tests and `init`. An endpoint raceproof can't test gets a reason code, never a crash.

## Testing rules
- Every acceptance criterion in `docs/SPEC.md` has at least one test whose name starts with its number (`TestAC5_2_LockWaitIsNotAVerdict`). Two exceptions: AC10.1 is proved by the `action-test` workflow job, and AC10.4 is checked by hand on the playground repo.
- Database tests get a disposable server from `pgtemp.ForTest(t)`: `RACEPROOF_TEST_DATABASE_URL` when set, else `127.0.0.1:55432` when `make db` is running, else a temporary cluster from `initdb` on PATH. Each test creates its own database and drops it afterwards. With `RACEPROOF_REQUIRE_DB=1` (set by `make check` and CI), a missing server fails the test instead of skipping it.
- Every test that starts an app process uses `apptest.NoOrphans(t)`, which fails if any process from the test's process groups is still alive at the end.
- The testbed runs in-process (`testbed.Handler`) in most tests. Tests of the managed app re-execute the test binary as the app (`TestMain` checks `RACEPROOF_TESTBED_ADDR`).
- Tests never use the network beyond loopback.
- Never weaken, skip or delete a test to make it pass. If a test is wrong, fix it in its own `test:` commit that explains why.

## Git rules
- One branch per phase, `phase-<N>-<slug>`, cut from an up-to-date main: `git switch main && git pull --ff-only`.
- Conventional Commits, one logical change per commit, subject at most 72 characters. Use the planned messages in `docs/PLAN.md`.
- From the first code commit on, every commit passes `make check`.
- Never commit secrets, `.env` files, `.raceproof/` or `.claude/state/`.
- Never force-push and never push to main. The only push to main is Phase 0's initial `gh repo create --push`.
- One PR per phase, opened with `gh pr create`. The human merges it with a merge commit. Tags and releases are the human's job.

## Known gotchas
- Holding a connection works at the next ReadyForQuery after the k-th statement. A driver that pipelines (sends its next message before ReadyForQuery arrives) moves the hold to the next boundary; the event records `pipelined: true` (AC1.8).
- Waiting for a lock is not evidence of safety (see Rules). It only tells raceproof to release request 1 so request 2 can finish.
- Postgres 18 and later can use protocol 3.2, where the BackendKeyData secret is longer than 4 bytes. Read only the first 4 bytes, the backend PID, and forward the rest untouched.
- Simple-protocol drivers (psycopg2, Django's default, Rails, pgx in simple mode) inline the values into the SQL text. Fingerprints normalize literals (`internal/sqltext`), and reports hide literal values unless `--show-values` is given.
- pgx in simple-protocol mode refuses to run unless `client_encoding` is UTF8; the testbed's DSN sets it.
- `log.Fatal` and `os.Exit` skip deferred cleanup. An early prototype left the app running on port 18080 after a fatal error, and the next run silently talked to the stale app. Cleanup of the app's process group lives in `app.Manager.Stop`, which `cli` calls on every path, including signals.
- `TRUNCATE` needs an ACCESS EXCLUSIVE lock. An app connection left idle in a transaction blocks the reset; the admin session's `lock_timeout` turns that into a clear error (AC4.6).
- Columns filled by sequences differ between runs whenever a transaction rolls back after taking a value. They're compared as placeholders by default (ADR 0002).
- The Stop hook blocks the end of a turn while lint or tests fail, and gives up after 3 tries. Only the human may create `.claude/state/allow-red` to pause it.
- Pro plan limits: one phase per session. If usage runs low, stop at a green commit, write PROGRESS with the exact next step, and end the session.
