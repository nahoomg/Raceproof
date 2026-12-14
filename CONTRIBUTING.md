# Contributing to raceproof

Thanks for helping. raceproof is small on purpose, so please open an issue before a large change.

## Set up

You need Go (the version in `go.mod`), golangci-lint v2, and Docker or Postgres 16 or later.

```bash
make db      # a throwaway Postgres 19 on 127.0.0.1:55432
make check   # golangci-lint, then every test with -race
make build   # writes bin/raceproof
```

Database tests never skip under `make check`: start `make db` first, or point `RACEPROOF_TEST_DATABASE_URL` at a disposable server.

## Rules

- Every acceptance criterion in `docs/SPEC.md` has a test whose name starts with its number, such as `TestAC5_2_LockWaitIsNotAVerdict`.
- Commits follow Conventional Commits, one logical change each, and every commit passes `make check`.
- Runtime dependencies are `github.com/jackc/pgx/v5` and `github.com/BurntSushi/toml` only. Ask in an issue before adding one.
- The proxy forwards every byte unchanged. Results come only from comparing database states, never from timing or lock waits.
- Reports never say "race-free", "safe", "proven safe", "verified" or "guaranteed".

## Found a race in someone else's app?

That's often a security bug. Report it privately to that project, never in a public issue here. See `SECURITY.md` for raceproof's own vulnerabilities.
