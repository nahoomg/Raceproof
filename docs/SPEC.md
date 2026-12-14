# raceproof: specification (v1.0.0)

## 1. Summary

raceproof answers one question about an HTTP endpoint backed by Postgres: can two concurrent requests leave the database in a state that no one-at-a-time order could produce? It runs the user's app with its database connection pointed at a proxy. It sends the endpoint's request once to learn which SQL statements it runs. Then, for each boundary between those statements, it runs request 1 up to that boundary, holds it there, runs request 2 to completion, and releases request 1. It compares the final database state with the states that one-at-a-time runs produce. A difference that repeats on every rerun is a race. raceproof reports the hold point, the two requests' statements in order, the rows that differ, a likely fix, and a command that replays the interleaving.

It ships as one Go binary, `raceproof`, with a composite GitHub Action in the same repository.

## 2. Problem and user

The user is a backend developer whose endpoint reads a value and then writes based on it: a balance, a stock count, a coupon's "used" flag, an "email taken" check. Tests send one request at a time, so they pass. In production, two requests arrive a few milliseconds apart, both read the old value, and both write. The card pays twice, the last item sells twice, two accounts share one email. Load tests rarely hit the window, and when they do, nobody can tell why. Researchers have collected 93 real-world concurrency bugs of this kind from open-source database applications, and the research systems that find them never became everyday tools (docs/RESEARCH.md).

raceproof turns "could this race?" into a reproducible check. In the demo, a gift-card shop's naive redeem endpoint passes its one-at-a-time behaviour (200, then 409 "insufficient balance"), and seconds later raceproof shows that holding request 1 after its `SELECT` lets both requests return 200: two orders, one card.

The second user is a reviewer in CI. The GitHub Action posts the same findings as a PR comment.

## 3. Scope

### 3.1 Terms
- **Endpoint:** a named HTTP request from the config, optionally paired with a different request (`with`).
- **Request 1 and request 2:** the two requests of one experiment. Without `with`, they are the same request.
- **Statement:** one completed SQL statement seen by the proxy: a CommandComplete, or an ErrorResponse while a statement was in flight.
- **Trace:** the statements a request runs when it runs alone right after a reset, with noise removed. Its length is n.
- **Hold point k:** the boundary after statement k of request 1's trace, for k from 1 to n−1.
- **Interleaving:** one run in which request 1 is held at hold point k, request 2 runs to completion (or until it waits for request 1's lock), and request 1 is released.
- **Serial state:** the canonical database state after one-at-a-time runs: request 1 then request 2, and for a `with` pair also request 2 then request 1.
- **Noise:** statements the app runs on its own (health checks, job polling), and columns whose values differ between identical one-at-a-time runs (timestamps, random IDs).
- **Result:** for each interleaving, one of `same`, `race`, `flaky` or `inconclusive` (§6.7).
- **Verdict:** for each endpoint, one of `race`, `no-race-found`, `inconclusive` or `skipped` (§6.7).

### 3.2 MVP features and acceptance criteria

**F1. The wire proxy** (§6.1, §6.2)
- **AC1.1** The proxy listens on `proxy.listen` (default `127.0.0.1:6544`). An SSLRequest or GSSENCRequest gets the single byte `N`, and the client continues in plaintext. Through the proxy, pgx connects with `sslmode=prefer` and `sslmode=disable`, and fails with `sslmode=require`.
- **AC1.2** Bytes pass through unchanged in both directions. A test tees both sides of a session that runs a simple query, an extended query with binary parameters, `COPY ... FROM STDIN`, `COPY ... TO STDOUT`, `LISTEN` and `NOTIFY`, and a 2 MiB text value. The bytes the client sent equal the bytes the server received, and the reverse.
- **AC1.3** Authentication passes through untouched: SCRAM-SHA-256 works on Postgres 16, 17, 18 and 19 in CI, and trust works on a temporary cluster (`pgtemp.Temporary`).
- **AC1.4** Each connection records its backend PID from BackendKeyData, and it equals `pg_backend_pid()` queried through that connection, including on servers that use protocol 3.2.
- **AC1.5** Each CommandComplete, and each ErrorResponse while a statement is in flight, produces one statement event. The event holds the connection ID, backend PID, SQL text, command tag or `ERROR <SQLSTATE>`, a timestamp, and the transaction status from the next ReadyForQuery (`I`, `T` or `E`). For the simple protocol, the SQL text is the query string, and each statement of a multi-statement query gets its own event with that string. For the extended protocol, it's the text of the prepared statement behind the executed portal, named or unnamed.
- **AC1.6** A CancelRequest is forwarded to the server on a fresh connection. Cancelling a `pg_sleep(10)` through the proxy with a pgx context deadline ends the query with SQLSTATE 57014 within 2 seconds.
- **AC1.7** `Hold(k)` holds the connection that completes the k-th non-noise statement after the call. The next ReadyForQuery on that connection is delivered, and the client's next message waits in the proxy until `Release()`. Other connections keep flowing. `Held()` reports the connection, its backend PID and the statement it completed. `go test -race` stays clean with traffic running while `Hold` and `Release` are called.
- **AC1.8** When a client sends its next message before the ReadyForQuery that would start a hold (pipelining), the hold applies at the following boundary on that connection, and `Held()` reports `pipelined: true`.

**F2. Configuration and the app** (§4.2, §6.3)
- **AC2.1** `raceproof.toml` is read strictly: `version = 1` is required, and an unknown key or a wrong type exits 2, naming the key. `${NAME}` is expanded from the environment in every string, and an undefined variable exits 2, naming it. raceproof sets `RACEPROOF_PROXY_ADDR` (the proxy's host:port) before expanding.
- **AC2.2** `app.command` starts in a new process group, in `app.cwd`, with `app.env` added to raceproof's environment. Its stdout and stderr go to `.raceproof/app.log`, truncated at the start of each run. raceproof polls `app.ready_url` every 100 ms until it returns a 2xx status. If `app.ready_timeout` (default 30s) passes first, or the app exits, raceproof exits 3 and prints the last 20 lines of the log.
- **AC2.3** On every exit path (normal end, error, SIGINT, SIGTERM), raceproof sends SIGTERM to the app's process group, then SIGKILL after 5 seconds. A test app that ignores SIGTERM and starts a child process leaves no process behind.
- **AC2.4** An endpoint's request is `method`, `path` (joined to `app.base_url`), `headers`, and a body from `body` or `body_file`, sent with `app.request_timeout` (default 10s). raceproof records the status and the first 2 KiB of the response body.
- **AC2.5** An endpoint without `with` sends the same request twice. With `with`, request 1 is the endpoint's own request and request 2 is the `with` request.

**F3. Traces** (§4.1, §6.3)
- **AC3.1** Before any experiment, raceproof waits 2 seconds with the app running and no requests sent. Every statement fingerprint seen in that window is noise: it isn't part of any trace and doesn't count towards a hold.
- **AC3.2** `raceproof trace` resets the database and sends each endpoint's request alone. It prints the status and the numbered statements: normalized SQL, command tag, and `tx` when the connection was inside a transaction after the statement.
- **AC3.3** If an endpoint's solo request returns a 5xx status, times out, or runs no statements, the endpoint is `skipped` with reason `solo-failed`, `solo-timeout` or `no-statements`.

**F4. Database state** (§6.4, §6.5)
- **AC4.1** raceproof covers ordinary and partitioned tables in `database.schemas`, except those in `compare.ignore_tables`. For each one it reads the primary key, the columns filled by identity or a `nextval` default (surrogate columns), the foreign-key columns that reference surrogate columns, and every sequence in those schemas.
- **AC4.2** The snapshot reset restores the baseline exactly. After a reset, every table's COPY output (§6.4) equals the baseline byte for byte once each table's lines are sorted, and every sequence's `last_value` and `is_called` are restored. The test schema covers foreign keys in both directions, a self-referencing foreign key, identity and serial columns, a partitioned table, a table without a primary key, NULLs, `bytea`, `jsonb`, and text containing tabs, newlines and backslashes.
- **AC4.3** The canonical state replaces surrogate columns (unless `compare.exact_ids = true`), noise columns and `compare.ignore_columns` with a placeholder, sorts each table's rows, and compares tables as multisets of rows.
- **AC4.4** Noise columns: raceproof runs the one-at-a-time order twice. A column is noise when the sorted list of its values differs between the two runs. If the two runs still differ once noise is masked (different row counts, for example), the endpoint is `skipped` with reason `unstable-baseline`.
- **AC4.5** With `database.reset = "command"`, raceproof runs `database.reset_command` in its own process group, with a 60-second timeout, instead of the snapshot reset. A non-zero exit stops the run with exit code 3.
- **AC4.6** The admin session sets `lock_timeout = '5s'`. If the reset can't get its locks, raceproof exits 3 and names each blocking backend PID with its state and the first 200 characters of its query.

**F5. Interleavings and verdicts** (§6.6, §6.7)
- **AC5.1** For an endpoint whose request 1 trace has n statements, raceproof runs one interleaving for each hold point k from 1 to n−1, in order. For a `with` pair it also runs the other direction: request 2 held at each of its own hold points, with request 1 inside.
- **AC5.2** While request 1 is held, raceproof checks every 10 ms whether request 2's backend is blocked by request 1's backend (`pg_blocking_pids`). After 50 ms of blocking, it releases request 1 and records `waited_for_lock: true`. That flag never decides a result.
- **AC5.3** Each interleaving gets a result. `same`: the final canonical state equals a serial state. `race`: it differs, and it differs again in each of `--confirm` more runs (default 2). `flaky`: it differs in some runs and not others. `inconclusive`, with a reason: `diverged` (request 1 ran a different statement at k, or finished before reaching k), `request-timeout`, or `hold-not-reached`.
- **AC5.4** An endpoint's verdict is `race` if any interleaving is `race`; otherwise `inconclusive` if any is `flaky` or `inconclusive`; otherwise `no-race-found`. Skipped endpoints keep their reason.
- **AC5.5** For the testbed (§12), the results match §12.2 exactly, hold point by hold point.
- **AC5.6** Two runs on the testbed produce the same JSON report apart from timings and the values of noise columns.
- **AC5.7** Endpoints run one at a time, in config order. Once `--budget` seconds (default 300) have passed, the remaining endpoints are `skipped` with reason `budget`.

**F6. Reports and exit codes** (§4.4, §4.5, §4.8)
- **AC6.1** The text report lists every endpoint, races first. For each race it shows the hold point's statement, the statuses one at a time and interleaved, a per-table row diff (for example `orders: 1 row → 2 rows`), the likely fix and the replay command. It ends with a summary line.
- **AC6.2** `--write json=PATH` writes the schema of §4.4, and `--json` prints it to stdout instead of the text report. Every run also writes it to `.raceproof/last.json`.
- **AC6.3** `--write markdown=PATH` writes the PR comment of §4.5. Its first line is `<!-- raceproof-report -->`, and each race includes a Mermaid sequence diagram of its interleaving.
- **AC6.4** Exit codes follow §4.8. `--fail-on race` (the default) exits 1 when any endpoint is `race`; `--fail-on inconclusive` also exits 1 on `inconclusive`; `--fail-on never` exits 0 after any completed run.
- **AC6.5** No report, in any format, contains "race-free", "safe", "proven safe", "verified" or "guaranteed". A test checks every format's output for the testbed.
- **AC6.6** Reports redact secrets: the database password; the values of `Authorization`, `Cookie`, `Proxy-Authorization` and any header whose name contains `token`, `secret` or `key` (case-insensitive); and SQL literal values, which appear as `?` unless `--show-values` is given.

**F7. Fix hints and replay** (§6.8, §6.9)
- **AC7.1** Each race gets the hints of §6.8, chosen from the trace around its hold point. In the testbed, the naive redeem gets H1, the autocommit redeem gets H3 and H1, and the naive signup gets H2.
- **AC7.2** `raceproof replay ID` (IDs look like `redeem-naive@2`, read from `.raceproof/last.json`) runs that interleaving once. It prints a timeline: both requests' statements in order, the hold and release, any lock wait, the statuses and the state diff. It exits 1 when the race reproduced and 0 when it didn't.

**F8. Demo** (§4.7)
- **AC8.1** `raceproof demo` runs the testbed shop through the proxy and prints the text report. The shop is the raceproof binary itself, re-executed with the hidden subcommand `__testbed`. The demo exits 0 when the results match §12.2, and otherwise exits 4 with "the demo didn't reproduce; please open an issue".
- **AC8.2** Without `--db`, the demo starts a temporary Postgres cluster with `initdb` and `pg_ctl` from PATH or `/usr/lib/postgresql/*/bin`, and removes it afterwards unless `--keep` is given. As root, or when the binaries are missing, it exits 3 and prints the Docker command of §4.7.
- **AC8.3** It finishes in under 30 seconds on a laptop. A test fails if it takes more than 60.

**F9. Safety** (§7)
- **AC9.1** raceproof refuses a database host that isn't loopback (`localhost`, `127.0.0.0/8`, `::1`) or a Unix socket, and exits 3, unless `--allow-remote-db` is given.
- **AC9.2** With `database.reset = "snapshot"`, raceproof checks that the database user is a superuser before touching anything. If not, it exits 3 and suggests `reset = "command"`.
- **AC9.3** The size guard: a baseline with more than 100,000 rows in total, or more than 50 MiB of COPY text, exits 3 unless `--max-rows` raises the row limit.
- **AC9.4** Before the first reset, raceproof prints to stderr which database, on which host, will have how many tables truncated and restored.
- **AC9.5** raceproof refuses a `proxy.listen` address that isn't loopback, and exits 2.

**F10. GitHub Action** (§4.6)
- **AC10.1** `action.yml` builds raceproof from the action's own checkout with `actions/setup-go`, runs `raceproof check` with the given config, appends the Markdown report to the job summary, sets the `verdict` output, and exits with raceproof's exit code.
- **AC10.2** With `comment: true`, it updates its earlier comment, found by the `<!-- raceproof-report -->` marker, or creates one. On a read-only token (pull requests from forks) it prints a warning and continues.
- **AC10.3** It refuses `pull_request_target` with an error and exit code 2.
- **AC10.4** On the playground repo, a PR that switches the testbed's redeem endpoint to the naive version gets a comment listing the race, and the job fails. This one is checked by hand (§12.4) and recorded in PROGRESS; it has no automated test.

### 3.3 Non-goals
- Proving that an endpoint has no races. raceproof tries one hold point per run and two requests. Three requests and two hold points per run are v0.2 candidates.
- Databases other than Postgres. MySQL is a v0.2 candidate.
- State outside the database: Redis, in-memory caches, queues, files.
- TLS between the app and the proxy, or between the proxy and the server.
- Attaching to an app you started yourself (a long-running proxy with a control socket). v0.2.
- Load testing, timing-based fuzzing, and sending requests to apps you don't run.
- Windows. macOS probably works (raceproof is pure Go), but CI covers Linux only.

### 3.4 Cut line (if behind schedule)
Cut in this order: the Action's sticky comment (keep the job summary); the Mermaid diagrams (keep the text timeline); `with` pairs (AC2.5 and the reverse direction in AC5.1); `replay` (AC7.2); `reset = "command"` (AC4.5). Never cut the byte-exact relay (AC1.2), the state comparison (AC4.3, AC4.4), the confirmation runs (AC5.3), the lock-wait rule (AC5.2), the safety guards (F9), the cleanup of the app's process group (AC2.3), or the wording rule (AC6.5).

## 4. Interfaces

### 4.1 CLI
```text
raceproof check   [--config FILE] [--endpoint NAME ...] [--confirm N] [--budget SECONDS]
                  [--fail-on {race,inconclusive,never}] [--json] [--write json=PATH]
                  [--write markdown=PATH] [--show-values] [--allow-remote-db]
                  [--max-rows N] [--no-color] [-v]
raceproof trace   [--config FILE] [--endpoint NAME ...] [--show-values] [-v]
raceproof replay  ID [--config FILE] [--show-values]
raceproof demo    [--db URL] [--keep] [--json]
raceproof init    [--force]
raceproof version
```
- `--config` defaults to `raceproof.toml` in the current directory. `--endpoint` selects endpoints by name and can repeat.
- `-v` prints progress, the noise statements and the hold events to stderr.
- `--write` can repeat. `--json` and the text report are mutually exclusive on stdout.
- `init` writes the template of §4.3 to `raceproof.toml`. It refuses to overwrite an existing file without `--force` (exit 2).
- `version` prints `raceproof <version> (<commit>, <go version>)`, with values set at build time through `-ldflags`.
- Colour is on when stdout is a terminal, and off with `--no-color` or when `NO_COLOR` is set.

### 4.2 Configuration: `raceproof.toml`
| Key | Type | Default | Meaning |
|---|---|---|---|
| `version` | integer | required | Must be `1`. |
| `database.url` | string | required | The real database, reached directly. A superuser when `reset = "snapshot"`. |
| `database.schemas` | list of strings | `["public"]` | Schemas whose tables are reset and compared. |
| `database.reset` | `"snapshot"` or `"command"` | `"snapshot"` | How to restore the database between runs (§6.4). |
| `database.reset_command` | list of strings | `[]` | Required when `reset = "command"`. |
| `proxy.listen` | string | `"127.0.0.1:6544"` | Loopback `host:port` only (AC9.5). Not expanded. |
| `app.command` | list of strings | required | The app's command line. |
| `app.cwd` | string | `"."` | Relative to the config file. |
| `app.env` | table of strings | `{}` | Added to raceproof's environment. |
| `app.ready_url` | string | required | Polled until it returns a 2xx status. |
| `app.ready_timeout` | duration | `"30s"` | Go duration syntax. |
| `app.base_url` | string | required | Joined with each request's `path`. |
| `app.request_timeout` | duration | `"10s"` | Per HTTP request. |
| `[[endpoint]]` | array of tables | at least one | |
| `endpoint.name` | string | required | Unique; lowercase letters, digits and hyphens. |
| `endpoint.method` | string | `"POST"` | |
| `endpoint.path` | string | required | Path and query string. |
| `endpoint.headers` | table of strings | `{}` | |
| `endpoint.body` / `endpoint.body_file` | string | none | At most one of the two. `body_file` is relative to the config file. |
| `endpoint.with` | table | none | A different request 2: `method`, `path`, `headers`, `body`, `body_file`. |
| `compare.ignore_tables` | list of strings | `[]` | `schema.table` or `table`. |
| `compare.ignore_columns` | list of strings | `[]` | `table.column` or `schema.table.column`. |
| `compare.exact_ids` | boolean | `false` | Compare surrogate columns by value (ADR 0002). |

Every string except `proxy.listen` expands `${NAME}` from the environment. `RACEPROOF_PROXY_ADDR` is set to `proxy.listen` before expansion, so `app.env` can point the app at the proxy.

### 4.3 The `init` template
```toml
# raceproof configuration: https://github.com/nahoomg/raceproof
version = 1

[database]
# The real database, reached directly (not through the proxy). Use a disposable
# local database: raceproof truncates and restores its tables between runs.
url = "postgres://postgres:postgres@127.0.0.1:5432/app_test"
schemas = ["public"]

[app]
# raceproof starts your app with these settings and stops it at the end.
command = ["./bin/server"]
ready_url = "http://127.0.0.1:8080/healthz"
base_url = "http://127.0.0.1:8080"

[app.env]
# Point the app at the proxy instead of the database.
DATABASE_URL = "postgres://postgres:postgres@${RACEPROOF_PROXY_ADDR}/app_test?sslmode=disable"

[[endpoint]]
name = "redeem-gift-card"
method = "POST"
path = "/gift-cards/GIFT50/redeem"
headers = { "Content-Type" = "application/json" }
body = '{"amount_cents": 5000}'
```

### 4.4 JSON report (`"schema": 1`)
```json
{
  "schema": 1,
  "tool": {"name": "raceproof", "version": "1.0.0"},
  "server_version": "19.1",
  "seconds": 1.4,
  "verdict": "race",
  "counts": {"race": 4, "no-race-found": 3, "inconclusive": 0, "skipped": 0},
  "endpoints": [
    {
      "name": "redeem-naive",
      "verdict": "race",
      "reason": null,
      "requests": [{"method": "POST", "path": "/redeem/naive?code=GIFT50&amount=5000"}],
      "solo_status": 200,
      "serial_statuses": [[200, 409]],
      "noise_columns": ["public.orders.created_at"],
      "statements": [
        {"n": 1, "sql": "begin", "tag": "BEGIN", "in_tx": true},
        {"n": 2, "sql": "SELECT balance_cents FROM gift_cards WHERE code = $1", "tag": "SELECT 1", "in_tx": true}
      ],
      "interleavings": [
        {
          "id": "redeem-naive@2",
          "held": 1,
          "after": 2,
          "sql": "SELECT balance_cents FROM gift_cards WHERE code = $1",
          "waited_for_lock": false,
          "pipelined": false,
          "statuses": [200, 200],
          "result": "race",
          "reason": null,
          "runs": 3,
          "differing_runs": 3,
          "diff": [{"table": "public.orders", "serial_rows": 1, "rows": 2}],
          "hints": ["H1"],
          "timeline": [{"request": 1, "n": 1, "sql": "begin", "tag": "BEGIN", "ms": 0.3}]
        }
      ]
    }
  ]
}
```
- `held` is which request was held (1, or 2 in the reverse direction of a `with` pair). `serial_statuses` has one pair per serial order.
- `result` is `same`, `race`, `flaky` or `inconclusive`, and `reason` is set for `inconclusive` (§6.7). `diff` lists only the tables that differ from the closest serial state, the one with the fewest differing rows.
- `timeline` is the run's statements in the order the proxy saw them (§6.9). Literal values are `?` unless `--show-values` was given.
- Lists are sorted (endpoints in config order, statements by `n`, interleavings by direction then `after`) so that two runs compare equal apart from timings (AC5.6).

### 4.5 Markdown report (the PR comment)
````markdown
<!-- raceproof-report -->
## raceproof: 1 endpoint with a race, out of 3

| Endpoint | Verdict | Interleavings |
|---|---|---|
| `redeem-gift-card` | ❌ race at hold points 2, 3, 4 | 4 |
| `signup` | ✅ no race found | 3 |
| `apply-coupon` | ⚠️ inconclusive: request-timeout at hold point 2 | 3 |

### ❌ `redeem-gift-card`: race at hold point 2
Request 1 was held after `SELECT balance_cents FROM gift_cards WHERE code = $1`. One at a time, the statuses are 200 and 409. Interleaved, they're 200 and 200, in 3 runs out of 3.

| Table | One at a time | Interleaved |
|---|---|---|
| `public.orders` | 1 row | 2 rows |

```mermaid
sequenceDiagram
  participant R1 as Request 1
  participant DB as Postgres
  participant R2 as Request 2
  R1->>DB: begin
  R1->>DB: SELECT balance_cents FROM gift_cards WHERE code = $1
  Note over R1: held by raceproof
  R2->>DB: begin
  R2->>DB: SELECT balance_cents FROM gift_cards WHERE code = $1
  R2->>DB: UPDATE gift_cards SET balance_cents = $1 WHERE code = $2
  R2->>DB: INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)
  R2->>DB: commit
  Note over R2: 200
  Note over R1: released
  R1->>DB: UPDATE gift_cards SET balance_cents = $1 WHERE code = $2
  R1->>DB: INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)
  R1->>DB: commit
  Note over R1: 200
```

**Likely fix (H1):** lock the row you read, with `SELECT ... FOR UPDATE` in the same transaction, or make the change one atomic statement: `UPDATE ... SET balance = balance - $1 WHERE ... AND balance >= $1`.

Replay it locally: `raceproof replay redeem-gift-card@2`

<sub>raceproof 1.0.0 · "No race found" means none of the interleavings raceproof tried changed the outcome. It isn't a guarantee.</sub>
````
Only the first race of each endpoint gets a full section; the others are listed by hold point. The comment stays under GitHub's 65,536-character limit by truncating timelines first.

### 4.6 GitHub Action (`action.yml`, composite)
Inputs: `config` (default `raceproof.toml`), `fail-on` (default `race`), `args` (extra arguments, default empty), `comment` (default `false`), `github-token` (default `${{ github.token }}`). Output: `verdict` (`race`, `inconclusive`, `no-race-found` or `error`).

Steps:
1. If `github.event_name` is `pull_request_target`, print an error explaining why (the job would run the PR's code with write access) and exit 2.
2. Set up Go with `actions/setup-go`, using `go-version-file: ${{ github.action_path }}/go.mod`, and build raceproof from the action's own checkout into `$RUNNER_TEMP`.
3. Run `raceproof check --config <config> --fail-on <fail-on> --write json=$RUNNER_TEMP/raceproof.json --write markdown=$RUNNER_TEMP/raceproof.md <args>`, and keep its exit code.
4. Append the Markdown report to `$GITHUB_STEP_SUMMARY`, and set `verdict` from the JSON (`error` when no JSON was written).
5. With `comment: true` on a `pull_request` event: find the bot comment that starts with `<!-- raceproof-report -->` and update it, or create one, through `gh api`. A 403 (read-only token on a fork) prints a warning and continues.
6. Exit with raceproof's exit code.

The action uploads nothing else: `.raceproof/app.log` can contain secrets.

Usage, shown in the README:
```yaml
name: raceproof
on: pull_request
permissions:
  contents: read
  pull-requests: write
jobs:
  raceproof:
    runs-on: ubuntu-24.04
    services:
      postgres:
        image: postgres:19
        env:
          POSTGRES_PASSWORD: postgres
        ports: ["5432:5432"]
        options: >-
          --health-cmd "pg_isready -U postgres"
          --health-interval 2s --health-timeout 5s --health-retries 30
    steps:
      - uses: actions/checkout@<full commit SHA>  # pin, with the version in a comment
      - run: make build && ./bin/migrate up   # your app's own build and migrations
      - uses: nahoomg/raceproof@v1
        with:
          config: raceproof.toml
          comment: true
```

### 4.7 Demo (`raceproof demo`)
`raceproof demo [--db URL] [--keep] [--json]`:
1. Get a server: with `--db`, a superuser URL on a loopback server; otherwise a temporary cluster (AC8.2) on a free port in a temp directory, created with `initdb --encoding=UTF8 --locale=C --auth=trust` and started with `pg_ctl` and `-c listen_addresses=127.0.0.1`.
2. Create the database `raceproof_demo_<8 hex digits>` and load the testbed schema (§12.1).
3. Start the shop by re-executing the raceproof binary as `raceproof __testbed --addr 127.0.0.1:<free port>`, with `DATABASE_URL` pointing at the proxy.
4. Run `check` on the seven endpoints of §12.2 with default settings, and print the text report (or JSON with `--json`).
5. Compare the results with §12.2 (AC8.1). Stop the shop, then drop the database and stop the temporary cluster unless `--keep` is given, in which case the report says where they are.

Without `--db` and without usable binaries, or when running as root, the demo exits 3 and prints:
```text
raceproof demo needs Postgres 16 or later. Start a throwaway one with Docker:
  docker run --rm -d --name raceproof-demo -p 55432:5432 -e POSTGRES_PASSWORD=postgres postgres:19
then run:
  raceproof demo --db postgres://postgres:postgres@127.0.0.1:55432/postgres
```

### 4.8 Exit codes
| Code | Meaning |
|---|---|
| 0 | The run completed, and no endpoint failed the `--fail-on` policy. |
| 1 | The run completed, and at least one endpoint failed it (by default: a race). |
| 2 | Usage or configuration error. |
| 3 | Environment error: database unreachable or refused by a guard, not a superuser, the app didn't start or get ready, a reset failed, a port is in use. |
| 4 | Internal error, or the demo didn't reproduce. |

## 5. Architecture

```text
cmd/raceproof      main: os.Exit(cli.Main(os.Args, os.Stdout, os.Stderr))
internal/cli       flags, subcommands, signal handling, output, exit codes
internal/config    raceproof.toml → Config (strict decoding, ${NAME} expansion, validation)
internal/wire      Proxy: Serve, Mark/Events, Hold, Release, Held, SetNoise, Close
internal/sqltext   Normalize, Fingerprint, Kind, Tables, HasLockingClause (pure)
internal/app       Manager: Start, WaitReady, Stop (process group); Client: Send; RunCommand
internal/pgtemp    a temporary Postgres cluster for the demo and tests; ForTest(t)
internal/dbstate   Admin: Guards, Introspect, Baseline, Reset, Raw, Canonical, NoiseColumns, BlockedBy
internal/explore   Runner: Calibrate, Trace, Serial, Interleave, Confirm, Verdict
internal/hints     hints from a trace and a hold point (pure)
internal/report    Text, JSON, Markdown with Mermaid, Redact
internal/testbed   Handler(pool) and Schema, the demo shop (§12.1)
internal/demo      runs the demo: server, schema, shop, check, comparison with §12.2
internal/apptest   NoOrphans(t), a test helper
```

**One `check` run:**
1. `config` parses and validates the file (AC2.1, AC9.5). `cli` sets `RACEPROOF_PROXY_ADDR` first.
2. `dbstate` connects directly to `database.url`, applies the guards (AC9.1, AC9.2), introspects the schemas (AC4.1), takes the baseline with the size guard (AC9.3), and prints the truncation notice (AC9.4).
3. `wire` starts listening. `app` starts the app and waits until it's ready (AC2.2).
4. `explore` calibrates noise (AC3.1), then for each endpoint: the solo trace (AC3.3), two serial runs for noise columns and the serial states (AC4.4), the interleavings with confirmations (AC5.1–AC5.3), the verdict (AC5.4) and the hints (AC7.1).
5. `app` stops the app's process group (AC2.3), `wire` closes, `dbstate` closes, `report` renders, and `cli` writes the outputs and returns the exit code.

**Concurrency.** The proxy runs two goroutines per connection, one per direction, and guards its shared state with one mutex. `explore` runs one experiment at a time. During an interleaving, the two HTTP requests run in their own goroutines, while the explore goroutine itself polls for lock waits through the single admin connection. The admin connection is a `*pgx.Conn` used from that one goroutine only.

**Run directory.** `.raceproof/` next to the config holds `app.log` and `last.json`. `cli` creates it and adds a `.gitignore` containing `*` inside it.

## 6. Algorithms

### 6.1 The relay
1. **Startup.** For each accepted connection, read startup packets: an Int32 length that includes itself, then an Int32 code.
   - `80877103` (SSLRequest) and `80877104` (GSSENCRequest): write the single byte `N` and read the next packet.
   - `80877102` (CancelRequest): open a new TCP connection to the server, write the packet unchanged, and close both connections.
   - Anything else is a StartupMessage (protocol 3.0 is `196608`, 3.2 is `196610`). Connect to the server at the host and port of `database.url`, write the packet unchanged, and start relaying in both directions.
2. **Messages.** After startup, every message is a type byte, an Int32 length that includes itself but not the type byte, and a payload. The relay decodes only the types listed below. It reads those whole. Every other type is streamed with `io.CopyN` after its 5-byte header, so a large `DataRow` or `CopyData` never has to fit in memory. Everything is written unchanged and flushed in order.
3. **Client to server, decoded:** `Q` Query (the SQL text); `P` Parse (statement name and SQL text); `B` Bind (portal name and statement name); `E` Execute (portal name); `C` Close (drops a statement or portal from the maps); `S` Sync; `X` Terminate.
4. **Server to client, decoded:** `K` BackendKeyData (the first 4 bytes of the payload are the backend PID; the secret key that follows can be longer than 4 bytes under protocol 3.2); `C` CommandComplete (the tag); `E` ErrorResponse (the field with code `C` is the SQLSTATE); `Z` ReadyForQuery (the status byte `I`, `T` or `E`); `I` EmptyQueryResponse; `s` PortalSuspended.
5. **Statements in flight.** A `Q` marks the connection as running a simple query until the next `Z`. Each `E` (Execute) appends its portal's SQL to a per-connection queue. A `C` (CommandComplete), or an `E` (ErrorResponse) while something is in flight, completes the head of the queue, or the simple query, and emits a statement event (AC1.5). `I` and `s` complete the head of the queue without an event. `Z` clears the queue and fills in the transaction status of every event since the previous `Z`.
6. **Events.** Each event records a monotonic timestamp, the connection ID (a counter), the backend PID, the SQL text, the tag or `ERROR <SQLSTATE>`, the fingerprint (§6.3) and, once `Z` arrives, `in_tx` (status `T` or `E`). `Mark()` returns the current event count, and `Events(since)` returns copies.

### 6.2 Holding a connection
- `Hold(k)` clears the counters and arms the proxy. While it's armed and nothing is pending or held, each event whose fingerprint isn't noise increments a counter. When the counter reaches k, that event's connection becomes *pending*.
- When the pending connection's server-to-client goroutine reads the next `Z`, it marks the connection *held*, creates the connection's gate (an open channel), signals `Held`, and then forwards the `Z`. The client-to-server goroutine checks the gate before forwarding each message, and while the gate is open it waits on it.
- Pipelining: if the client-to-server goroutine forwarded a message on the pending connection after the k-th completion was read but before the `Z`, the hold waits for the following `Z` on that connection, and `Held()` reports `pipelined: true`.
- `Release()` closes the gate if there is one and disarms the proxy. It's idempotent.
- `Held()` returns the connection ID, the backend PID, the completed event, and `pipelined`. `SetNoise(fingerprints)` replaces the noise set.
- One mutex guards the counters, the pending and held connections, and the event list. Neither goroutine holds it while it waits on a socket or a gate.

### 6.3 Requests, noise and traces
- **Fingerprints** (`sqltext.Normalize`): remove comments (`--` to the end of the line, and nested `/* */`); replace string literals (`'...'` with `''` escapes, `E'...'` with backslash escapes, and dollar-quoted `$tag$...$tag$`) and numeric literals with `?`; keep `$1`-style parameters, identifiers and keywords; collapse whitespace to single spaces; trim. The fingerprint is the normalized text. Normalizing twice gives the same result.
- **Noise** (AC3.1): with the app running and ready, `Mark()`, wait 2 seconds, and pass every fingerprint in `Events(mark)` to `SetNoise`.
- **Solo trace**: reset, `Mark()`, send the request, wait for the response, then wait until the proxy has had no new events for 50 ms (at most 1 second). The trace is the non-noise events since the mark, numbered from 1.
- **Attribution during an interleaving** (for the timeline, §6.9): events before the hold belong to the held request. While it's held, events on other connections belong to the inside request. After the release, events on the held connection belong to the held request; events on a connection that carried the inside request's events belong to it until its response arrives; everything else belongs to the held request.

### 6.4 Snapshot and reset
- **Introspection** (AC4.1), on the admin connection:
  - Tables: `SELECT c.oid::regclass::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = ANY($1) AND c.relkind IN ('r', 'p') AND NOT c.relispartition ORDER BY 1`, minus `compare.ignore_tables`. A partitioned table is handled through its parent.
  - Columns: from `pg_attribute`, excluding dropped columns and generated columns (`attgenerated <> ''`), in `attnum` order. That list is the table's column list for every COPY.
  - Surrogate columns: `attidentity <> ''`, or a default expression that starts with `nextval(`. Then every foreign-key column (from `pg_constraint`, `contype = 'f'`) that references a surrogate column, repeated until nothing changes.
  - Primary keys from `pg_index` (`indisprimary`).
  - Sequences: `SELECT format('%I.%I', schemaname, sequencename), last_value, start_value FROM pg_sequences WHERE schemaname = ANY($1)`.
- **Baseline**: for each table, `COPY (SELECT <column list> FROM <table>) TO STDOUT` into memory, through `pgconn.CopyTo`. The size guard (AC9.3) counts rows and bytes here.
- **Reset** (`reset = "snapshot"`), one transaction on the admin connection:
  ```sql
  BEGIN;
  SET LOCAL session_replication_role = replica;  -- FK and user triggers off while restoring
  TRUNCATE <every table>;                         -- one statement, never CASCADE
  COPY <table> (<column list>) FROM STDIN;        -- each table, from the baseline (pgconn.CopyFrom)
  SELECT setval(<seq>, <last_value>, true);       -- or setval(<seq>, <start_value>, false) when last_value is NULL
  COMMIT;
  ```
  `TRUNCATE` fails when a table outside the list references one inside it. raceproof then exits 3 and names both tables. COPY writes identity columns as given, like `OVERRIDING SYSTEM VALUE`.
- The admin session runs `SET lock_timeout = '5s'` once after connecting (AC4.6). When a reset fails on a lock timeout, raceproof reads `pg_stat_activity` for the backends in `pg_blocking_pids(pg_backend_pid())` and reports them.
- **Raw state**: the same COPY as the baseline, split into lines per table.

### 6.5 The canonical state and the serial states
- **Canonical state**: for each table, in name order, split each COPY line on tabs. COPY's text format escapes tabs, newlines and backslashes inside values, so the split is exact. Replace masked positions with `∗`, rejoin, and sort the lines. The mask is the surrogate columns (unless `compare.exact_ids`), the noise columns, and `compare.ignore_columns`.
- **Noise columns** (AC4.4): run the serial order twice. For each table and column, compare the sorted list of that column's values in the two runs. A column whose lists differ is noise. If the canonical states of the two runs still differ once noise is masked, the endpoint is `skipped` with reason `unstable-baseline`. For a `with` pair, both orders are run twice, and noise is the union.
- **Serial states**: the canonical state of the second run of each order. A pair has two, and an endpoint without `with` has one.
- **Comparison**: an interleaving is `same` when its canonical state equals a serial state, string for string. Otherwise it differs, and its `diff` is computed per table against the serial state with the fewest differing rows, as multiset differences: rows added and rows removed.
- HTTP statuses are recorded and shown, but they never decide a result (ADR 0002).

### 6.6 The interleaving loop
```text
calibrate noise                                     # §6.3, AC3.1
for each endpoint, in config order, while the budget lasts:
    reset; trace1 = solo(request 1)                 # AC3.3
    if with: reset; trace2 = solo(request 2)
    serial runs → noise columns and serial states   # §6.5
    directions = [(held 1, inside 2, trace1)] (+ [(held 2, inside 1, trace2)] for a pair)
    for each direction, for k in 1 .. len(trace)-1:
        r = interleave(direction, k)
        if r differs: run it --confirm more times    # race if every run differs, flaky otherwise
    verdict (§6.7), hints for the first race (§6.8)

interleave(direction, k):
    reset; proxy.Hold(k); send the held request in a goroutine
    wait for Held(), the held request's response, or request_timeout
        response first          → release; inconclusive "diverged"
        timeout                 → release; inconclusive "hold-not-reached"
    if Held().event fingerprint ≠ trace[k].fingerprint → release; inconclusive "diverged"
    send the inside request in a goroutine
    every 10 ms until the inside response arrives or request_timeout passes:
        if a backend has been blocked by the held backend for ≥ 50 ms (pg_blocking_pids):
            waited_for_lock = true; stop waiting
    proxy.Release()
    wait for both responses (request_timeout each) → otherwise inconclusive "request-timeout"
    wait for the proxy to be quiet for 50 ms
    differs = canonical(raw state) is not a serial state
```
The lock check runs on the admin connection: `SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, with the held backend's PID.

### 6.7 Results, verdicts and reason codes
- Interleaving results: `same`, `race`, `flaky` and `inconclusive` (AC5.3). Endpoint verdicts: `race`, `no-race-found`, `inconclusive` and `skipped` (AC5.4).

| Reason | Applies to | Meaning |
|---|---|---|
| `solo-failed` | endpoint | The request alone returned a 5xx status. |
| `solo-timeout` | endpoint | The request alone didn't respond within `request_timeout`. |
| `no-statements` | endpoint | The request alone ran no SQL statement. |
| `unstable-baseline` | endpoint | Two identical one-at-a-time runs ended in different states. |
| `budget` | endpoint | `--budget` ran out before this endpoint started. |
| `diverged` | interleaving | The held request ran a different statement at k, or finished before reaching k. |
| `hold-not-reached` | interleaving | The held request didn't complete k statements within `request_timeout`. |
| `request-timeout` | interleaving | A request didn't respond within `request_timeout` after the release. |

### 6.8 Fix hints
Hints come from the held request's trace: the statement at the hold point, and the statements after it. Table names come from `sqltext.Tables` (after `FROM` and `JOIN`, `UPDATE`, `INSERT INTO` and `DELETE FROM`, with quotes and schemas handled). A SELECT has a locking clause when `sqltext.HasLockingClause` finds `FOR UPDATE`, `FOR NO KEY UPDATE`, `FOR SHARE` or `FOR KEY SHARE` outside literals and comments.
- **H1 read, then update.** The hold statement is a SELECT without a locking clause, and the held request later runs an UPDATE on a table that the SELECT read. Text: "Lock the row you read, with `SELECT ... FOR UPDATE` in the same transaction, or make the change one atomic statement: `UPDATE <table> SET <column> = <column> - $1 WHERE ... AND <column> >= $1`."
- **H2 check, then insert.** The hold statement is a SELECT without a locking clause, and the held request later runs an INSERT into a table that the SELECT read. Text: "Let the database enforce it: add a UNIQUE (or exclusion) constraint on the columns you check, and handle the conflict with `INSERT ... ON CONFLICT DO NOTHING`, or turn error 23505 into a 409."
- **H3 no transaction.** The hold statement, and the held request's next write after it, both have `in_tx` false. Text: "These statements run outside a transaction, so each one commits on its own. Put them in one transaction first." H3 comes before H1 or H2 when both apply.
- **H4 otherwise.** Text: "Serialize this critical section: lock the rows it depends on with `SELECT ... FOR UPDATE`, or run it at SERIALIZABLE isolation and retry on SQLSTATE 40001."

Each hint is printed as "Likely fix", never as a fix that raceproof verified.

### 6.9 Replay and the timeline
`raceproof replay ID` reads `.raceproof/last.json`, finds the endpoint by name in the current config (exit 2 if it's gone), and runs that interleaving once with full event capture. The timeline prints one line per event: the milliseconds since the first event, `R1` or `R2`, the SQL (normalized unless `--show-values`), and the tag. The hold, any lock wait, the release and each response appear as marker lines, followed by the statuses and the state diff against the closest serial state.

## 7. Security and trust rules
1. **Disposable local databases only.** The guards of F9 run before the first reset: loopback hosts only unless `--allow-remote-db` (AC9.1); a superuser check (AC9.2); the size guard (AC9.3); and a notice naming the database, host and table count (AC9.4). The README says in its first screen that raceproof truncates tables.
2. **A plaintext proxy on loopback only** (AC9.5). raceproof answers SSLRequest with `N` and never connects to the server with TLS.
3. **Secrets stay out of reports** (AC6.6). `database.url` is always printed with its password as `****`. `.raceproof/` gets its own `.gitignore`, and the app log never leaves the machine: the Action uploads nothing but the report.
4. **It runs the user's code.** `app.command` runs with the user's permissions. The Action refuses `pull_request_target` (AC10.3), which would run a PR's code with write access.
5. **Disclosure.** The README tells users that a race in someone else's app is often a security bug, and points them to private disclosure. The Phase 8 campaign follows §9.3.

## 8. Stack and repository layout

### 8.1 Stack (versions checked Dec 14, 2026)
- Go 1.27 (1.27.4 is the current patch release). `go.mod` says `go 1.27`.
- `github.com/jackc/pgx/v5` v5.13.0, the latest on Dec 14, 2026; it needs Go 1.25 or later.
- `github.com/BurntSushi/toml`, the latest v1.x, pinned in Phase 0.
- Development: golangci-lint v2 (2.13 or later) and GoReleaser v2 (2.19 or later, Phase 7).
- Postgres 16, 17, 18 and 19 in CI. Postgres 19 was released on Nov 19, 2026.
- GitHub Actions are pinned to full commit SHAs, with the version in a comment. Phase 0 looks each one up with `gh api repos/<action>/releases/latest --jq .tag_name`, then `gh api repos/<action>/commits/<tag> --jq .sha`.

### 8.2 Layout
```text
.
├── action.yml                      # Phase 7
├── cmd/raceproof/main.go
├── internal/
│   ├── apptest/   app/   cli/   config/   dbstate/   demo/
│   ├── explore/   hints/   pgtemp/   report/   sqltext/
│   ├── testbed/   (shop.go, schema.sql)
│   └── wire/
├── campaign/                       # Phase 8: apps.toml and notes; cache/ and out/ are ignored
├── docs/                           # SPEC, PLAN, PROGRESS, RESEARCH, CAMPAIGN, adr/
├── .github/workflows/ci.yml        # Phase 0
├── .github/workflows/release.yml   # Phase 7
├── .golangci.yml  .goreleaser.yaml  Makefile  go.mod  go.sum
└── README.md  LICENSE  CHANGELOG.md  CONTRIBUTING.md  SECURITY.md
```

### 8.3 `Makefile`
```make
.PHONY: check fmt lint test build db db-stop testbed-db demo

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
PKG := github.com/nahoomg/raceproof
LDFLAGS := -X $(PKG)/internal/cli.version=$(VERSION) -X $(PKG)/internal/cli.commit=$(COMMIT)

check: lint test

fmt:
	golangci-lint fmt

lint:
	golangci-lint run

test:
	RACEPROOF_REQUIRE_DB=1 go test -race -count=1 ./...

build:
	go build -ldflags "$(LDFLAGS)" -o bin/raceproof ./cmd/raceproof

db:
	docker start raceproof-pg >/dev/null 2>&1 || docker run -d --name raceproof-pg -p 55432:5432 -e POSTGRES_PASSWORD=postgres postgres:19 >/dev/null
	until docker exec raceproof-pg pg_isready -U postgres >/dev/null 2>&1; do sleep 0.5; done

db-stop:
	docker rm -f raceproof-pg >/dev/null 2>&1 || true

testbed-db:
	docker exec raceproof-pg psql -U postgres -qc 'DROP DATABASE IF EXISTS raceproof_dev' -c 'CREATE DATABASE raceproof_dev'
	docker exec -i raceproof-pg psql -U postgres -q -d raceproof_dev < internal/testbed/schema.sql

demo: build
	./bin/raceproof demo --db postgres://postgres:postgres@127.0.0.1:55432/postgres
```

### 8.4 `.golangci.yml`
```yaml
version: "2"
linters:
  default: standard
  enable:
    - bodyclose
    - errorlint
    - gocritic
    - gosec
    - misspell
    - noctx
    - unconvert
    - unparam
  settings:
    gosec:
      excludes:
        - G204  # running the user's app command and initdb is the point
  exclusions:
    presets:
      - std-error-handling  # unchecked Close and fmt.Fprint* errors are fine
    rules:
      - path: _test\.go
        linters: [gosec]
        text: G101  # tests use the throwaway databases' fake passwords
formatters:
  enable:
    - gofmt
    - goimports
  settings:
    goimports:
      local-prefixes:
        - github.com/nahoomg/raceproof
```

### 8.5 `.github/workflows/ci.yml`
```yaml
name: ci
on:
  pull_request:
  push:
    branches: [main, "claude/**"]
permissions:
  contents: read
jobs:
  lint:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@<sha>  # <version>
      - uses: actions/setup-go@<sha>  # <version>
        with:
          go-version-file: go.mod
      - uses: golangci/golangci-lint-action@<sha>  # <version>
        with:
          version: <latest v2.x>
  test:
    runs-on: ubuntu-24.04
    strategy:
      fail-fast: false
      matrix:
        postgres: ["16", "17", "18", "19"]
    services:
      postgres:
        image: postgres:${{ matrix.postgres }}
        env:
          POSTGRES_PASSWORD: postgres
        ports: ["55432:5432"]
        options: >-
          --health-cmd "pg_isready -U postgres"
          --health-interval 2s --health-timeout 5s --health-retries 30
    env:
      RACEPROOF_TEST_DATABASE_URL: postgres://postgres:postgres@127.0.0.1:55432/postgres?sslmode=disable
      RACEPROOF_REQUIRE_DB: "1"
    steps:
      - uses: actions/checkout@<sha>  # <version>
      - uses: actions/setup-go@<sha>  # <version>
        with:
          go-version-file: go.mod
      - run: go test -race -count=1 ./...
  ci:
    if: always()
    needs: [lint, test]
    runs-on: ubuntu-24.04
    steps:
      - run: test "${{ needs.lint.result }}" = success && test "${{ needs.test.result }}" = success
```
The `ci` job is the one required check, so the matrix can change without touching branch protection.

### 8.6 Release files (Phase 7 writes them, Phase 8 uses them)
`.goreleaser.yaml`:
```yaml
version: 2
project_name: raceproof
builds:
  - main: ./cmd/raceproof
    env: [CGO_ENABLED=0]
    goos: [linux, darwin, windows]
    goarch: [amd64, arm64]
    ldflags:
      - -s -w -X github.com/nahoomg/raceproof/internal/cli.version={{.Version}} -X github.com/nahoomg/raceproof/internal/cli.commit={{.ShortCommit}}
archives:
  - formats: [tar.gz]
    format_overrides:
      - goos: windows
        formats: [zip]
checksum:
  name_template: checksums.txt
release:
  draft: true
changelog:
  disable: true
```
`.github/workflows/release.yml` runs on tags `v*` with `permissions: contents: write, id-token: write, attestations: write`. It checks out with `fetch-depth: 0` and sets up Go from `go.mod`. It writes the tag's CHANGELOG section to `$RUNNER_TEMP/notes.md` with `awk -v v="${GITHUB_REF_NAME#v}" '$0 ~ "^## \\[" v "\\]" {f=1; next} /^## \[/ {f=0} f' CHANGELOG.md`. Then it runs `goreleaser release --clean --release-notes "$RUNNER_TEMP/notes.md"` through `goreleaser/goreleaser-action` with `version: "~> v2"`, and attests `dist/*.tar.gz`, `dist/*.zip` and `dist/checksums.txt` with `actions/attest-build-provenance`. The release is a draft; the human publishes it.

## 9. Quality system

### 9.1 Tests
- Unit tests per package, named after the acceptance criteria.
- Fuzz tests: `sqltext.Normalize` never panics and is idempotent; the relay's message reader never panics on random input, and returns the bytes it was given.
- `pgtemp.ForTest(t)` returns a superuser URL for a fresh database on a disposable server, chosen as CLAUDE.md describes, and drops the database in `t.Cleanup`. `pgtemp.Temporary(t)` starts a throwaway cluster with trust authentication; it skips when `initdb` isn't available.
- `apptest.NoOrphans(t)` records the process groups that `app.Manager` starts during the test (through a test hook), and at cleanup fails if any process in them is alive (from `/proc`).
- Report outputs are checked against golden files in `testdata/`, updated with `go test ./internal/report -update`.
- The end-to-end test (§12.4) runs in CI on every Postgres version.

### 9.2 Test schemas
- The testbed (§12.1) for the explore, report, demo and end-to-end tests.
- `internal/dbstate/testdata/schema.sql` for AC4.2: two tables with foreign keys in both directions (one deferrable), a self-referencing foreign key, identity and serial columns, a generated column, a partitioned table with two partitions, a table without a primary key, NULLs, `bytea`, `jsonb`, and text containing tabs, newlines and backslashes, all with seed rows.

### 9.3 The campaign (the launch gate)
`campaign/apps.toml` lists the apps, and `campaign/<app>/raceproof.toml` holds each app's config. For each app:
1. Run it from its own repository, with Postgres on a loopback port. If the app runs in Docker, give the app container `network_mode: host` so it can reach the proxy, or run the app outside Docker.
2. Configure 2 to 5 endpoints that change state (redeem, check out, reserve, vote, follow, sign up), with whatever login headers the app needs.
3. Run `raceproof check --write json=campaign/out/<app>.json`.
4. For each race, start the app fresh and run `raceproof replay <ID>` three times, then read the code path. Label it a real race or an artifact.
5. For each endpoint without a race, check by hand whether a lock, a constraint or an atomic update protects it, and record that.

`docs/CAMPAIGN.md` records apps (by anonymous label until fixed), endpoints, verdicts, labels and run times. The details stay in `campaign/out/`, which isn't committed.

**Gate:** at least 3 apps and 12 endpoints; every race reproduces 3 times out of 3 from a fresh start; no race on an endpoint checked as protected.

**Disclosure:** report each real race privately, following the project's SECURITY.md. The launch posts don't name an app until its maintainers have fixed the race or agreed to disclosure.

Starting list, not yet checked: Saleor (Django; checkout, vouchers, gift cards), Medusa (Node; carts, promotions), Cal.com (Next.js and Prisma; bookings), Mastodon (Rails; favourites, follows, poll votes), Lemmy (Rust; votes), Discourse (Rails; likes). Phase 6 picks three that run locally with Postgres and replaces the rest.

## 10. Distribution
- GitHub releases: GoReleaser builds a draft with binaries for Linux, macOS and Windows on amd64 and arm64, `checksums.txt`, and build provenance that `gh attestation verify` can check. The human publishes it.
- `go install github.com/nahoomg/raceproof/cmd/raceproof@latest`.
- The Action: `uses: nahoomg/raceproof@v1`. At each release the human moves the `v1` tag.
- No Homebrew tap in v1.0.0.

## 11. Decisions (resolved Dec 14, 2026)
1. **Names.** Product and binary `raceproof`; module `github.com/nahoomg/raceproof`. The GitHub repository already exists as `nahoomg/Raceproof`. GitHub resolves repository names case-insensitively, so the lowercase module path and `uses: nahoomg/raceproof@v1` both resolve to it; the module path stays lowercase.
2. **GitHub owner and visibility.** Owner `nahoomg`, name `nahom`. The repo is public.
3. **Defaults.** Kept as proposed: `confirm = 2`, `budget = 300`, idle window 2 s, lock-wait threshold 50 ms, lock poll 10 ms, `request_timeout = 10s`, `ready_timeout = 30s`, size guard 100,000 rows or 50 MiB.
4. **Postgres versions** in CI: 16 to 19.
5. **Playground repo** for Phase 7: `nahoomg/raceproof-playground`, public, archived after launch. Creating it is a human step.
6. **Campaign apps** (§9.3): keep the starting list; Phase 6 narrows it to three.
7. **Branches (environment).** Development runs in Claude Code cloud sessions, which push only to the session's `claude/...` branch. Phases are committed in order on that branch instead of `phase-<N>-<slug>` branches, and the human opens PRs and protects the default branch. CI also runs on pushes to `claude/**` so every phase gets a CI run without a PR.

## 12. End-to-end verification scenario

### 12.1 The testbed shop
`internal/testbed/schema.sql`:
```sql
CREATE TABLE gift_cards (
  code text PRIMARY KEY,
  balance_cents int NOT NULL CHECK (balance_cents >= 0)
);
CREATE TABLE orders (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  card_code text NOT NULL REFERENCES gift_cards (code),
  amount_cents int NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE users (
  id serial PRIMARY KEY,
  email text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE users_unique (
  id serial PRIMARY KEY,
  email text NOT NULL UNIQUE
);
INSERT INTO gift_cards VALUES ('GIFT50', 5000);
```

`internal/testbed/shop.go`:
```go
// Package testbed is the demo shop: one gift card, and endpoints that redeem
// it or sign up a user, some written with a race and some without.
package testbed

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema creates the shop's tables and its one gift card.
//
//go:embed schema.sql
var Schema string

const selectBalance = "SELECT balance_cents FROM gift_cards WHERE code = $1"

// Handler serves the shop's endpoints on pool.
func Handler(pool *pgxpool.Pool) http.Handler {
	s := &shop{pool: pool}
	cached, simple := pgx.QueryExecModeCacheStatement, pgx.QueryExecModeSimpleProtocol
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /redeem/naive", s.redeem(selectBalance, cached))
	mux.HandleFunc("POST /redeem/naive-simple", s.redeem(selectBalance, simple))
	mux.HandleFunc("POST /redeem/locked", s.redeem(selectBalance+" FOR UPDATE", cached))
	mux.HandleFunc("POST /redeem/atomic", s.redeemAtomic)
	mux.HandleFunc("POST /redeem/autocommit", s.redeemAutocommit)
	mux.HandleFunc("POST /signup/naive", s.signup("users", false))
	mux.HandleFunc("POST /signup/unique", s.signup("users_unique", true))
	return mux
}

// Serve runs the shop on addr until ctx ends. The hidden `raceproof __testbed`
// subcommand calls it, so the demo needs no second binary.
func Serve(ctx context.Context, addr, dsn string) error {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: Handler(pool), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type shop struct{ pool *pgxpool.Pool }

func params(r *http.Request) (string, int) {
	amount, _ := strconv.Atoi(r.URL.Query().Get("amount"))
	return r.URL.Query().Get("code"), amount
}

// redeem reads the balance, checks it, and writes a new balance computed in
// Go. Without FOR UPDATE, two requests can both read the old balance.
func (s *shop) redeem(readSQL string, mode pgx.QueryExecMode) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		code, amount := params(r)
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var balance int
		if err := tx.QueryRow(ctx, readSQL, mode, code).Scan(&balance); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if balance < amount {
			http.Error(w, "insufficient balance", http.StatusConflict)
			return
		}
		if _, err := tx.Exec(ctx, "UPDATE gift_cards SET balance_cents = $1 WHERE code = $2", mode, balance-amount, code); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := tx.Exec(ctx, "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)", mode, code, amount); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintln(w, "ok")
	}
}

// redeemAtomic checks and updates in one statement, so the row lock decides.
func (s *shop) redeemAtomic(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	code, amount := params(r)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, "UPDATE gift_cards SET balance_cents = balance_cents - $1 WHERE code = $2 AND balance_cents >= $1", amount, code)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "insufficient balance", http.StatusConflict)
		return
	}
	if _, err := tx.Exec(ctx, "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)", code, amount); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintln(w, "ok")
}

// redeemAutocommit runs the naive steps without a transaction.
func (s *shop) redeemAutocommit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	code, amount := params(r)
	var balance int
	if err := s.pool.QueryRow(ctx, selectBalance, code).Scan(&balance); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if balance < amount {
		http.Error(w, "insufficient balance", http.StatusConflict)
		return
	}
	if _, err := s.pool.Exec(ctx, "UPDATE gift_cards SET balance_cents = $1 WHERE code = $2", balance-amount, code); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := s.pool.Exec(ctx, "INSERT INTO orders (card_code, amount_cents) VALUES ($1, $2)", code, amount); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintln(w, "ok")
}

// signup checks that the email is free, then inserts it. Only users_unique
// has a UNIQUE constraint behind the check.
func (s *shop) signup(table string, mapUnique bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		email := r.URL.Query().Get("email")
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE email = $1", email).Scan(&n); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if n > 0 {
			http.Error(w, "email taken", http.StatusConflict)
			return
		}
		if _, err := tx.Exec(ctx, "INSERT INTO "+table+" (email) VALUES ($1)", email); err != nil {
			var pgErr *pgconn.PgError
			if mapUnique && errors.As(err, &pgErr) && pgErr.Code == "23505" {
				http.Error(w, "email taken", http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintln(w, "ok")
	}
}
```
The table name in `signup` comes from the two constants above, never from the request. If gosec flags the string concatenation, suppress it on that line with a comment saying so.

The demo and the end-to-end test use these endpoints, in this order, with the DSN option `client_encoding=UTF8`: `redeem-naive` (`POST /redeem/naive?code=GIFT50&amount=5000`), `redeem-naive-simple`, `redeem-locked`, `redeem-atomic` and `redeem-autocommit` (the same query string), then `signup-naive` (`POST /signup/naive?email=sam@example.com`) and `signup-unique` (`POST /signup/unique?email=sam@example.com`).

### 12.2 Expected results
One at a time, every endpoint returns 200, then 409. Statuses below are request 1, then request 2. "waited" means `waited_for_lock: true`.

| Endpoint | n | Hold 1 | Hold 2 | Hold 3 | Hold 4 | Verdict | Hints |
|---|---|---|---|---|---|---|---|
| `redeem-naive` | 5 | same (409, 200) | race (200, 200) | race (200, 200), waited | race (200, 200), waited | race | H1 |
| `redeem-naive-simple` | 5 | same (409, 200) | race (200, 200) | race (200, 200), waited | race (200, 200), waited | race | H1 |
| `redeem-locked` | 5 | same (409, 200) | same (200, 409), waited | same (200, 409), waited | same (200, 409), waited | no-race-found | |
| `redeem-atomic` | 4 | same (409, 200) | same (200, 409), waited | same (200, 409), waited | | no-race-found | |
| `redeem-autocommit` | 3 | race (200, 200) | same (200, 409) | | | race | H3, H1 |
| `signup-naive` | 4 | same (409, 200) | race (200, 200) | race (200, 200) | | race | H2 |
| `signup-unique` | 4 | same (409, 200) | same (409, 200) | same (200, 409), waited | | no-race-found | |

Every race reproduces in 3 runs out of 3. The noise columns are `public.orders.created_at` for the five redeem endpoints, `public.users.created_at` for `signup-naive`, and none for `signup-unique`. Counts: `{"race": 4, "no-race-found": 3, "inconclusive": 0, "skipped": 0}`; verdict `race`; exit code 1.

The traces: `redeem-naive` and `redeem-locked` run `begin`, the SELECT, the UPDATE, the INSERT and `commit`; `redeem-atomic` runs `begin`, the UPDATE, the INSERT and `commit`; `redeem-autocommit` runs the SELECT, the UPDATE and the INSERT; both signups run `begin`, the count, the INSERT and `commit`. In `redeem-naive-simple`, the values are inlined: `SELECT balance_cents FROM gift_cards WHERE code = 'GIFT50'`, which normalizes to `... WHERE code = ?`.

### 12.3 Checked during planning
On Dec 14, 2026, a 650-line Go prototype of §6.1–§6.6 ran against this shop. It used Go 1.24.7, pgx v5.7.5 and Postgres 16.15 with SCRAM-SHA-256 authentication, on a 2-core Linux VM:
- All 23 hold points produced exactly the results and statuses of §12.2, and every race reproduced 3 times out of 3. The whole run took 1.0 to 1.4 seconds.
- pgx connected through the proxy with `sslmode=prefer` after the `N` reply, and SCRAM passed through untouched. BackendKeyData gave PIDs that matched the lock checks.
- At holds 3 and 4 of `redeem-naive`, request 2 waited for request 1's row lock and still wrote a second order. That's why a lock wait never decides a result.
- The noise columns were found automatically, and masking identity and serial columns kept the states comparable.
- In simple-protocol mode the trace showed inlined values (`'GIFT50'`, `'0'`), with the same results. pgx refused simple-protocol queries until `client_encoding` was UTF8.
- A `log.Fatal` path skipped the deferred cleanup and left the shop running on its port. The next run silently talked to the stale process. AC2.3 and `NoOrphans` exist because of that.

If the final implementation gives a different trace length for an endpoint (a newer pgx might drop `begin` from a trace), record it in PROGRESS and update §12.2 in a `docs:` commit, with the evidence.

### 12.4 `internal/explore/e2e_test.go::TestE2E_Testbed` (runs in CI)
1. Get a server with `pgtemp.ForTest(t)`, and load the testbed schema.
2. Write a config whose `app.command` re-executes the test binary as the shop (`RACEPROOF_TESTBED_ADDR` set; see CLAUDE.md), with the seven endpoints of §12.1.
3. Run `cli.Main` with `check --config <file> --write json=<tmp>/r1.json --write markdown=<tmp>/r.md`.
4. Expect the results of §12.2, hold point by hold point, the counts, and exit code 1.
5. Expect the Markdown report to start with `<!-- raceproof-report -->` and contain one Mermaid block per endpoint with a race.
6. Run again into `r2.json`, and expect it to equal `r1.json` apart from timings and noise values (AC5.6).
7. Expect the database's raw state to equal the baseline at the end, and `NoOrphans` to pass.

### 12.5 The Action on the playground repo (manual, Phase 7)
`nahoomg/raceproof-playground` holds a tiny app: the testbed shop as its own `main` package (`go run ./shop`), a `raceproof.toml` for the `redeem-locked` endpoint, and the usage workflow of §4.6 pointing at `nahoomg/raceproof@<the Phase 7 branch SHA>`. On main the job passes. A PR that changes the endpoint to the naive version must fail the job, put the report in the job summary, and post one PR comment listing the race. A second commit to the PR must update that comment, not add another.
