# raceproof

**Find the race conditions in your web API before your users do.** raceproof sits between your app and Postgres, replays two requests so that the second one runs entirely inside the first one's gap after each SQL statement, and tells you which interleavings change the final database state. It reports the interleaving, a replay command and a likely fix.

> **⚠️ raceproof truncates and restores the tables of the database you point it at, between every run.** Use a disposable local database, never production or shared data. By default it refuses non-local hosts, requires a superuser for its snapshot resets, and refuses databases over 100,000 rows or 50 MiB. It prints what it will truncate before it starts.

```text
$ raceproof demo
✗ redeem-naive: race at hold points 2, 3, 4
  POST /redeem/naive?code=GIFT50&amount=5000
  Request 1 was held after statement 2, SELECT balance_cents FROM gift_cards WHERE code = $1.
  One at a time, the statuses are 200 and 409. Interleaved, they're 200 and 200, in 3 runs out of 3.
  public.orders: 1 row → 2 rows
  Likely fix (H1): Lock the row you read, with SELECT ... FOR UPDATE in the same transaction, or make
  the change one atomic statement: UPDATE gift_cards SET balance_cents = balance_cents - $1 WHERE ... AND balance_cents >= $1.
  Replay: raceproof replay redeem-naive@2
...
✓ redeem-locked: no race found in 4 interleavings
✓ redeem-atomic: no race found in 3 interleavings
✓ signup-unique: no race found in 3 interleavings

4 endpoints with a race, 3 with no race found, 0 inconclusive, 0 skipped, in 8.2s
```

<!-- A 30-second GIF of the demo goes here (Phase 8). -->

## Why

Your endpoint reads a value and then writes based on it: a balance, a stock count, a coupon's "used" flag, an "email taken" check. Tests send one request at a time, so they pass. In production two requests arrive a few milliseconds apart, both read the old value, and both write. The card pays twice, the last item sells twice, two accounts share one email. Load tests rarely hit the window, and when they do, nobody can tell why.

raceproof doesn't wait for luck. It controls the timing: it holds request 1 after its k-th statement, runs request 2 to completion, releases request 1, and compares the final database state with the states you get one request at a time. Every hold point k gets its own run, and every difference is confirmed by reruns before it is reported.

## Install

```sh
go install github.com/nahoomg/raceproof/cmd/raceproof@latest
```

Or download a binary from the [releases](https://github.com/nahoomg/raceproof/releases). raceproof needs Postgres 16 or later. It is built and tested on Linux and macOS. The Windows binary works, but there raceproof stops only your app's own process at the end, not processes the app started.

## Try the demo (30 seconds)

The demo runs a small gift-card shop with seven endpoints, four of them naive, through raceproof.

```sh
raceproof demo
```

It needs `initdb` and `pg_ctl` on your PATH (or in `/usr/lib/postgresql/*/bin`) and doesn't run as root. Without them, start a throwaway Postgres with Docker:

```sh
docker run --rm -d --name raceproof-demo -p 55432:5432 -e POSTGRES_PASSWORD=postgres postgres:19
raceproof demo --db postgres://postgres:postgres@127.0.0.1:55432/postgres
```

## Quick start

1. In your app's repository, write a config:

   ```sh
   raceproof init
   ```

2. Edit `raceproof.toml`: the database URL (a disposable local database), the command that starts your app, its readiness URL, and the endpoints to test. Point the app at the proxy through `${RACEPROOF_PROXY_ADDR}`:

   ```toml
   version = 1

   [database]
   url = "postgres://postgres:postgres@127.0.0.1:5432/app_test"

   [app]
   command = ["./bin/server"]
   ready_url = "http://127.0.0.1:8080/healthz"
   base_url = "http://127.0.0.1:8080"

   [app.env]
   DATABASE_URL = "postgres://postgres:postgres@${RACEPROOF_PROXY_ADDR}/app_test?sslmode=disable"

   [[endpoint]]
   name = "redeem-gift-card"
   method = "POST"
   path = "/gift-cards/GIFT50/redeem"
   headers = { "Content-Type" = "application/json" }
   body = '{"amount_cents": 5000}'
   ```

3. See what each endpoint runs, then look for races:

   ```sh
   raceproof trace
   raceproof check
   ```

`check` exits 1 when it finds a race (`--fail-on` changes that), writes `.raceproof/last.json`, and can write a JSON report (`--write json=PATH`) or a Markdown PR comment (`--write markdown=PATH`). `raceproof replay redeem-gift-card@2` runs one interleaving again and prints its timeline.

### In CI

```yaml
- uses: nahoomg/raceproof@v1
  with:
    config: raceproof.toml
    comment: true
```

The Action builds raceproof, runs `check`, adds the report to the job summary and, with `comment: true`, keeps one comment on the PR up to date. It refuses `pull_request_target`, which would run a PR's code with write access.

## How it works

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

1. **A wire-protocol proxy.** raceproof listens on a loopback port and relays every byte between your app and Postgres unchanged. It reads the messages to see each statement complete, and it can hold one connection at the boundary after a statement.
2. **Traces.** It sends each request alone and records its statements, ignoring what the app runs on its own (health checks, job polling).
3. **One-at-a-time states.** It snapshots your tables, then runs the two requests one after the other, twice, restoring the snapshot each time. Columns that differ between identical runs (timestamps, random IDs) are masked, and so are sequence-filled IDs.
4. **Interleavings.** For each statement k, it restores the snapshot, holds request 1 after statement k, runs request 2 until it finishes (or waits for a lock request 1 holds), releases request 1, and compares the final state with the one-at-a-time states.
5. **Confirmation.** A difference counts as a race only if it happens again in every rerun (two more by default). Anything that doesn't repeat is reported as `flaky`.

A lock wait is not a verdict. In the demo's naive redeem, request 2 waits for request 1's row lock at holds 3 and 4 and still writes a second order.

## What "no race found" means

"No race found in N interleavings" means none of the N interleavings raceproof tried changed the final database state. It isn't a guarantee, for these reasons:

- raceproof tries two requests, with one hold point at a time. Races that need three requests, or two pauses, aren't covered.
- It compares database state only. A race whose only effect is an email sent twice, or a response body, isn't seen.
- It tests the requests you configure, with the data in your snapshot. A race that needs other data stays hidden.
- Code that doesn't reach the database through the proxy (a cache, another service) isn't held.

## Found a race in someone else's app?

A race in a payment, coupon, inventory or signup flow is often a security bug. Don't open a public issue. Use the project's private disclosure channel (a `SECURITY.md`, a security advisory, or a security contact) and give them time to fix it before you talk about it.

## Safety rules

- Local databases only, unless you pass `--allow-remote-db`.
- A superuser check before the first snapshot reset, and a size guard (100,000 rows or 50 MiB of data; `--max-rows` raises the row limit).
- The proxy listens on loopback only and doesn't speak TLS.
- Reports hide the database password, secret headers (`Authorization`, `Cookie`, and any header whose name contains `token`, `secret` or `key`) and SQL literal values (unless `--show-values`).
- `app.command` runs your code with your permissions.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Security reports: [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)
