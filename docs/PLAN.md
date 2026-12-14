# raceproof: phase plan

Each phase fits in one fresh Claude Code session. Run `/ship-phase <N>`.

**Order:** 0 → 1 → 2 → 3 → 4 → 5 → 6 → 7 → 8. Each phase builds on the one before it. Phases 5 and 6 touch different packages and could run at the same time in separate worktrees (5 ∥ 6); on the Pro plan, run them one after another anyway.

**Every phase ends the same way:**
1. `make check` passes, with `make db` running.
2. The phase's verification commands have run, and their output is in the PR.
3. The reviewer subagent finds no correctness gaps.
4. A PR is open.
5. PLAN and PROGRESS are updated.

Each `feat` commit includes the tests for what it adds. "The testbed" means the shop of SPEC §12.1.

---

## Phase 0: repo, scaffold, CI and the testbed
**Goal:** a public repo that lints and tests green against Postgres 16–19 in CI, with the testbed shop in place and its premise proven: one request at a time, every endpoint behaves correctly.

**Tasks**
- [x] Record the SPEC §11 decisions on main as `docs: resolve open decisions` (first-session prompt), before creating the repo. Replace `<owner>` and `<owner-name>` in every doc with the values from `gh api user` (done: `nahoomg`, `nahom`).
- [x] Check prerequisites and record the versions in PROGRESS: `go version` (1.27.x), `golangci-lint version` (2.x), `docker --version`, `gh auth status`. Run `make db` once the Makefile exists.
- [ ] Create the repo: `gh repo create raceproof --public --source . --remote origin --push` (or the name confirmed in the first session). *(Skipped: the repo already existed as `nahoomg/Raceproof`.)*
- [ ] Allow merge commits only: `gh repo edit --enable-merge-commit --enable-squash-merge=false --enable-rebase-merge=false --delete-branch-on-merge`. *(Human step: needs repo admin.)*
- [ ] `git switch -c phase-0-scaffold` *(Skipped: this environment allows one branch, `claude/magical-curie-q1htum`; SPEC §11 decision 7.)*
- [x] `go mod init github.com/nahoomg/raceproof`, then `go get github.com/jackc/pgx/v5@v5.13.0 github.com/BurntSushi/toml@latest`. `Makefile` as SPEC §8.3, `.golangci.yml` as §8.4, `.github/workflows/ci.yml` as §8.5, with every action pinned to a commit SHA looked up as §8.1 describes.
- [x] `cmd/raceproof/main.go` and `internal/cli`: `Main(args, stdout, stderr) int`, the `ExitError` type with its code (§4.8), the `version` command (§4.1), and usage errors that exit 2. Subcommands are registered as later phases add them. The hidden `__testbed --addr ADDR [--dsn DSN]` subcommand runs `testbed.Serve`, with the DSN from `--dsn` or `RACEPROOF_TESTBED_DSN`.
- [x] `internal/testbed/schema.sql` and `internal/testbed/shop.go`, exactly as SPEC §12.1.
- [x] `internal/pgtemp`: `ForTest(t)` and `Temporary(t)` as CLAUDE.md and SPEC §9.1 describe. `Temporary` refuses to run as root.
- [x] `internal/testbed/shop_test.go::TestTestbedOneAtATime`: load the schema into a fresh database, serve the shop in-process, and for each of the seven endpoints of §12.1 (resetting the schema between them) send the request twice in a row. Each must return 200, then 409. This proves the premise: the shop is correct one request at a time.
- [x] Docs and repo files:
  - LICENSE: MIT, 2027, with the name from `gh api user`
  - README stub: a one-sentence pitch and status "in development"
  - CONTRIBUTING.md
  - SECURITY.md: report vulnerabilities through GitHub's private vulnerability reporting (enable it with `gh api -X PUT repos/{owner}/{repo}/private-vulnerability-reporting`)
  - CHANGELOG.md: Keep a Changelog, with an `Unreleased` section
  - `.editorconfig`, with tabs for Go files and Makefiles
- [ ] Push, open the PR, and wait for CI to pass. *(Pushed and CI passed; the PR is the human's step.)*
- [ ] Protect main once CI has passed once: *(Human step.)*
  ```bash
  gh api -X PUT "repos/{owner}/{repo}/branches/main/protection" --input - <<'EOF'
  {"required_status_checks":{"strict":true,"contexts":["ci"]},"enforce_admins":true,"required_pull_request_reviews":null,"restrictions":null,"allow_force_pushes":false,"allow_deletions":false}
  EOF
  ```

**Acceptance criteria**
- `make check` exits 0 locally, and CI is green on the PR for all four Postgres versions.
- `go run ./cmd/raceproof version` prints `raceproof dev (<commit>, go1.27.x)`.
- An unknown subcommand prints usage to stderr and exits 2.
- The premise test passes.
- main requires the `ci` check, and the repo allows merge commits only.

**Tests to add:** `TestCLIVersion` and `TestCLIUnknownCommandExits2` in `internal/cli`; `TestTestbedOneAtATime` in `internal/testbed`; `TestPgtempForTestCreatesAndDrops` in `internal/pgtemp`.

**Verification (expected output)**
- `make db && make check`: exits 0.
- `go run ./cmd/raceproof version`: `raceproof dev (…, go1.27.…)`.
- `go test -race -run TestTestbedOneAtATime -v ./internal/testbed/`: `--- PASS`.
- `gh api "repos/{owner}/{repo}/branches/main/protection" --jq .required_status_checks.contexts`: `["ci"]`.

**Planned commits**
1. `build: add go module, Makefile and golangci-lint config`
2. `ci: add lint and a Postgres 16-19 test matrix`
3. `feat(cli): add version command, exit codes and usage errors`
4. `test: add the testbed shop and prove it works one request at a time`
5. `docs: add license, readme stub, contributing, security policy and changelog`

---

## Phase 1: the wire proxy
**Goal:** a proxy that relays Postgres traffic byte for byte, records every statement with its SQL and backend PID, and can hold one connection after its k-th statement.

**Cites:** SPEC §3.2 F1, §6.1, §6.2, §6.3 (fingerprints), ADR 0003.

**Tasks**
- [x] `internal/sqltext`: `Normalize` and `Fingerprint` (§6.3), with a fuzz test.
- [x] `internal/wire`: `Proxy` with `Serve(ln)` and `Close()`; the startup handling of §6.1 step 1 (SSL and GSSENC refusal, cancel relay); the message reader that decodes the listed types and streams the rest; and a fuzz test for the reader.
- [x] Statement events (§6.1 steps 5–6): in-flight tracking for both protocols, BackendKeyData PIDs, `Mark` and `Events`.
- [x] `Hold`, `Release`, `Held` and `SetNoise` (§6.2), including pipelining detection.
- [x] A test helper that tees both sides of a proxied session into buffers (AC1.2).

**Acceptance criteria:** AC1.1–AC1.8.

**Tests to add:**
- `TestAC1_1_SSLRequestGetsN`, `TestAC1_1_SSLModeRequireFails`
- `TestAC1_2_BytesUnchanged`: the session of AC1.2 through the tee
- `TestAC1_3_SCRAMPassesThrough`, `TestAC1_3_TrustPassesThrough` (with `pgtemp.Temporary`)
- `TestAC1_4_BackendPIDMatches`
- `TestAC1_5_SimpleProtocolEvents`, `TestAC1_5_ExtendedProtocolEvents`, `TestAC1_5_MultiStatementQuery`, `TestAC1_5_ErrorEventHasSQLSTATE`
- `TestAC1_6_CancelThroughProxy`
- `TestAC1_7_HoldAndRelease`: two connections, hold after statement 2 of one, the other keeps running, release, the held one finishes; run with `-race` and background traffic
- `TestAC1_8_PipelinedHoldMovesToNextBoundary`: a pgx batch
- `FuzzNormalize`, `FuzzReadMessage`

**Verification (expected output)**
- `make check`: exits 0.
- `go test -race -run 'TestAC1_' -v ./internal/wire/`: every test passes, none skipped.

**Planned commits**
1. `feat(sqltext): normalize and fingerprint SQL`
2. `feat(wire): relay startup, SSL refusal and cancel requests`
3. `feat(wire): decode messages and record statement events`
4. `feat(wire): hold a connection after its k-th statement`
5. `test(wire): fuzz the message reader`

---

## Phase 2: database state and safety guards
**Goal:** raceproof can take a baseline of a database, restore it exactly, reduce any state to a canonical form, find noise columns, see lock waits, and refuses unsafe databases.

**Cites:** SPEC §3.2 F4 (except AC4.5) and F9 (AC9.1–AC9.4), §6.4, §6.5, §7, §9.2, ADR 0002.

**Tasks**
- [x] `internal/dbstate.Open`: connect directly to `database.url`, set `lock_timeout`, and apply the guards (AC9.1, AC9.2). Unix-socket hosts count as local.
- [x] `Introspect` (AC4.1), with the column lists, surrogate columns (followed through foreign keys) and sequences of §6.4.
- [x] `Baseline` with the size guard (AC9.3), and the notice text of AC9.4 returned for `cli` to print.
- [x] `Reset` (§6.4), with the blocking-backend report of AC4.6.
- [x] `Raw`, `Canonical`, `NoiseColumns` and `Diff` (§6.5).
- [x] `BlockedBy(pid)`: the backends blocked by a given backend.
- [x] `internal/dbstate/testdata/schema.sql` as SPEC §9.2.

**Acceptance criteria:** AC4.1–AC4.4, AC4.6, AC9.1–AC9.4.

**Tests to add:**
- `TestAC4_1_Introspection`: the §9.2 schema, including the generated column excluded from column lists and the surrogate foreign keys
- `TestAC4_2_ResetRestoresExactly`: change every table (insert, update, delete, sequence calls), reset, and compare with the baseline
- `TestAC4_3_CanonicalMasksAndSorts`
- `TestAC4_4_NoiseColumnsFromTwoRuns`, `TestAC4_4_UnstableBaseline`
- `TestAC4_6_ResetBlockedNamesBackend`: a second connection left idle in a transaction
- `TestAC9_1_RemoteHostRefused`, `TestAC9_2_NonSuperuserRefused`, `TestAC9_3_SizeGuard`, `TestAC9_4_TruncationNotice`
- `TestBlockedByFindsWaiter`

**Verification (expected output)**
- `make check`: exits 0.
- `go test -race -run 'TestAC4_|TestAC9_' -v ./internal/dbstate/`: every test passes, none skipped.

**Planned commits**
1. `feat(dbstate): connect with safety guards and introspect tables`
2. `feat(dbstate): take a baseline and restore it exactly`
3. `feat(dbstate): add canonical state, noise columns and diffs`
4. `feat(dbstate): detect lock waits and name blocking backends`

---

## Phase 3: config, the managed app and `trace`
**Goal:** `raceproof trace` starts the user's app behind the proxy, calibrates noise, and prints each endpoint's statements, and the app never outlives raceproof.

**Cites:** SPEC §3.2 F2, F3, AC4.5, AC9.5, §4.1 (`trace`, `init`), §4.2, §4.3, §6.3.

**Tasks**
- [x] `internal/config`: strict TOML decoding (unknown keys come from BurntSushi's `MetaData.Undecoded`), `${NAME}` expansion with `RACEPROOF_PROXY_ADDR`, defaults and validation (AC2.1, AC9.5).
- [x] `internal/app`: `Manager` (process group, `.raceproof/app.log`, readiness, `Stop` with SIGTERM then SIGKILL), `Client.Send`, and `RunCommand` for `reset_command` (AC4.5).
- [x] `internal/apptest.NoOrphans(t)`.
- [x] `cli`: signal handling that stops the app on SIGINT and SIGTERM, the `.raceproof/` directory with its own `.gitignore`, and the commands `trace` and `init`.
- [x] `internal/explore`: `Calibrate` (AC3.1) and `Solo` (AC3.2, AC3.3).
- [x] The test binary re-executes itself as the shop when `RACEPROOF_TESTBED_ADDR` is set (`TestMain` in the packages that need it).
- [x] `testdata/testbed.toml` for manual runs: database `postgres://postgres:postgres@127.0.0.1:55432/raceproof_dev?sslmode=disable`; `app.command = ["go", "run", "./cmd/raceproof", "__testbed", "--addr", "127.0.0.1:18080"]` with `cwd = ".."`; `RACEPROOF_TESTBED_DSN` pointing at `${RACEPROOF_PROXY_ADDR}` with `sslmode=disable&client_encoding=UTF8`; and the seven endpoints of §12.1.

**Acceptance criteria:** AC2.1–AC2.5, AC3.1–AC3.3, AC4.5, AC9.5.

**Tests to add:**
- `TestAC2_1_UnknownKeyExits2`, `TestAC2_1_WrongTypeExits2`, `TestAC2_1_UndefinedVariableExits2`, `TestAC2_1_ProxyAddrExpands`
- `TestAC2_2_ReadyTimeoutShowsLog`, `TestAC2_2_AppExitBeforeReady`
- `TestAC2_3_ProcessGroupKilled`: an app that ignores SIGTERM and starts a child; `TestAC2_3_CleanupOnSIGINT`
- `TestAC2_4_RequestBuilt`, `TestAC2_5_WithPair`
- `TestAC3_1_IdleNoiseExcluded`: an app that polls the database every 200 ms
- `TestAC3_2_TraceTestbed`: the traces of §12.2
- `TestAC3_3_SkipReasons`, parametrized over the three reasons
- `TestAC4_5_ResetCommand`
- `TestAC9_5_ProxyListenLoopbackOnly`
- `TestInitWritesTemplate`, `TestInitRefusesOverwrite`

**Verification (expected output)**
- `make check`: exits 0.
- `make testbed-db && go run ./cmd/raceproof trace --config testdata/testbed.toml`: seven endpoints, each with status 200 and the statements of §12.2 (`redeem-naive`: 5, `redeem-atomic`: 4, `redeem-autocommit`: 3).
- `pgrep -f '__testbed'` right after: no output.

**Planned commits**
1. `feat(config): parse raceproof.toml strictly with env expansion`
2. `feat(app): manage the app's process group and send requests`
3. `feat(explore): calibrate noise and record solo traces`
4. `feat(cli): add trace and init commands with signal-safe cleanup`

---

## Phase 4: interleavings and `raceproof check`
**Goal:** `raceproof check` finds the four races of the testbed and no others, with every result confirmed. This is the magic moment.

**Cites:** SPEC §3.2 F5, §6.5, §6.6, §6.7, §12, ADR 0001, ADR 0002.

**Tasks**
- [x] `explore.Serial`: two runs of each order, noise columns and serial states (§6.5).
- [x] `explore.Interleave` (§6.6): hold, divergence check, lock watch, release, both responses, quiet wait, comparison, and the attribution of §6.3 for the timeline.
- [x] Confirmations, results, verdicts and the budget (AC5.3, AC5.4, AC5.7).
- [x] `cli check` with a short text summary: one line per endpoint with its verdict and hold points. The full reports come in Phase 5.
- [x] `internal/explore/e2e_test.go::TestE2E_Testbed`, steps 1–4, 6 and 7 of SPEC §12.4. Step 5 comes in Phase 5.

**Acceptance criteria:** AC5.1–AC5.7.

**Tests to add:**
- `TestAC5_1_HoldPointsInOrder`, `TestAC5_1_PairRunsBothDirections`
- `TestAC5_2_LockWaitIsNotAVerdict`: `redeem-naive` at hold 3 is `race` with `waited_for_lock: true`
- `TestAC5_3_FlakyWhenOnlySomeRunsDiffer`: a test app that writes a duplicate row only on every other run
- `TestAC5_3_DivergedWhenTraceChanges`
- `TestAC5_4_VerdictRules`, table-driven
- `TestAC5_5_TestbedResults`: every cell of §12.2
- `TestAC5_6_TwoRunsSameJSON`
- `TestAC5_7_BudgetSkipsRemaining`
- `TestE2E_Testbed`

**Verification (expected output)**
- `make check`: exits 0.
- `make testbed-db && go run ./cmd/raceproof check --config testdata/testbed.toml; echo "exit $?"`: four endpoints with `race` (`redeem-naive` and `redeem-naive-simple` at holds 2, 3, 4; `redeem-autocommit` at 1; `signup-naive` at 2, 3), three with `no-race-found`, then `exit 1`.

**Planned commits**
1. `feat(explore): run one-at-a-time baselines and find noise columns`
2. `feat(explore): run interleavings with hold, lock watch and release`
3. `feat(explore): confirm differences and assign results and verdicts`
4. `feat(cli): add check command with a summary`
5. `test: run the testbed end to end`

---

## Phase 5 (∥ 6): reports, fix hints, replay and exit codes
**Goal:** every race comes with a readable explanation (text, JSON and a Markdown PR comment with a Mermaid diagram), a likely fix and a replay command, with secrets redacted and the exit code following `--fail-on`.

**Cites:** SPEC §3.2 F6, F7, §4.4, §4.5, §4.8, §6.8, §6.9.

**Tasks**
- [x] `sqltext.Tables` and `sqltext.HasLockingClause`.
- [x] `internal/hints`: H1–H4 (§6.8).
- [x] `internal/report`: `Text` (colour rules of §4.1), `JSON` (schema 1), `Markdown` (marker, Mermaid, the 65,536-character cap) and `Redact` (AC6.6).
- [x] `cli`: `--json`, `--write`, `.raceproof/last.json`, `--fail-on` and the exit codes of §4.8.
- [x] `cli replay` (§6.9).
- [x] `TestE2E_Testbed` step 5.

**Acceptance criteria:** AC6.1–AC6.6, AC7.1, AC7.2.

**Tests to add:**
- `TestAC6_1_TextReportGolden`, `TestAC6_2_JSONReportGolden`, `TestAC6_3_MarkdownMarkerAndMermaid`
- `TestAC6_4_ExitCodes`, table-driven over `--fail-on` and verdicts
- `TestAC6_5_NoForbiddenWords`: every format, for the testbed
- `TestAC6_6_Redaction`: headers, the database password, literals with and without `--show-values`
- `TestAC7_1_HintsForTestbed`
- `TestAC7_2_ReplayReproduces`, `TestAC7_2_ReplayUnknownEndpointExits2`
- `TestTables`, `TestHasLockingClause`

**Verification (expected output)**
- `make check`: exits 0.
- `go run ./cmd/raceproof check --config testdata/testbed.toml --write markdown=/tmp/rp.md`, then `head -1 /tmp/rp.md`: `<!-- raceproof-report -->`.
- `go run ./cmd/raceproof replay redeem-naive@2 --config testdata/testbed.toml; echo "exit $?"`: a timeline with the hold after the SELECT, statuses 200 and 200, `public.orders: 1 row → 2 rows`, then `exit 1`.

**Planned commits**
1. `feat(hints): suggest likely fixes from the trace`
2. `feat(report): render text, JSON and Markdown with Mermaid timelines`
3. `feat(report): redact secrets and literal values`
4. `feat(cli): add replay, the fail-on policy and exit codes`

---

## Phase 6 (∥ 5): `raceproof demo` and the README
**Goal:** `raceproof demo` shows the magic moment on a machine with nothing but the binary and Postgres (or Docker), and the README sells it honestly.

**Cites:** SPEC §3.2 F8, §4.3, §4.7, §7, §10.

**Tasks**
- [x] `internal/demo` and `cli demo` (§4.7): the server from `--db` or `pgtemp`, the demo database, the re-executed shop, the check, the comparison with §12.2, and cleanup.
- [x] README: the pitch; a 30-second demo (GIF placeholder until Phase 8); install; quick start with `raceproof init`; how it works, with the Mermaid diagram of §4.5; what "no race found" means and doesn't; the safety warning about truncation in the first screen; and what to do about a race in someone else's app.
- [ ] Human step: choose the three campaign apps (SPEC §9.3), get them running locally, and record them in PROGRESS with the endpoints and login method. *(Open: needs the human.)*

**Acceptance criteria:** AC8.1–AC8.3.

**Tests to add:** `TestAC8_1_DemoMatchesExpected`, `TestAC8_1_DemoMismatchExits4` (with an altered expectation), `TestAC8_2_NoBinariesExits3` (empty PATH), `TestAC8_3_DemoUnder60Seconds`.

**Verification (expected output)**
- `make build && time ./bin/raceproof demo --db postgres://postgres:postgres@127.0.0.1:55432/postgres; echo "exit $?"`: the report of §12.2, `exit 0`, well under 30 seconds.
- On a machine with Postgres binaries and no Docker, `./bin/raceproof demo` does the same with a temporary cluster.

**Planned commits**
1. `feat(pgtemp): start a temporary cluster for the demo`
2. `feat(demo): run the testbed and compare with the expected results`
3. `docs: write the README with the demo, safety notes and disclosure advice`

---

## Phase 7: the GitHub Action and release config
**Goal:** a PR in another repo gets a raceproof comment and a failing job when it introduces a race, and the release pipeline is ready for v1.0.0.

**Cites:** SPEC §3.2 F10, §4.6, §8.6, §12.5.

**Tasks**
- [x] `action.yml` (composite) with its logic in `action/run.sh` and `action/comment.sh`, so tests can run them directly.
- [x] `.github/workflows/action-test.yml`: on pull requests, run `uses: ./` against the testbed with `continue-on-error: true`, then assert that the step failed and `verdict` is `race`.
- [x] `.goreleaser.yaml` and `.github/workflows/release.yml` (§8.6). Check them with `goreleaser check` and `goreleaser release --snapshot --clean` if GoReleaser is installed locally, or in a CI job on the PR.
- [ ] Human step: create `nahoomg/raceproof-playground` (ask first) and run the manual check of SPEC §12.5. Record the result, with links, in PROGRESS. *(Open: needs the human.)*

**Acceptance criteria:** AC10.1–AC10.3 by tests; AC10.4 by hand.

**Tests to add:** `TestAC10_2_UpdatesExistingComment` and `TestAC10_2_ReadOnlyTokenWarns`, with a fake `gh` on PATH that records its calls; `TestAC10_3_PullRequestTargetRefused`; the `action-test.yml` job for AC10.1.

**Verification (expected output)**
- `make check`: exits 0.
- The `action-test` job is green on the PR, and its log shows `verdict=race`.
- The playground PR shows a failing job, the report in its summary, and one updated comment (links in PROGRESS).

**Planned commits**
1. `feat(action): add composite action with job summary and verdict`
2. `feat(action): add sticky PR comment and pull_request_target guard`
3. `ci: test the action against the testbed`
4. `build: add GoReleaser config and release workflow`

---

## Phase 8: the campaign, v1.0.0 and the demo video
**Goal:** evidence from real apps that passes the gate, and a published v1.0.0.

**Cites:** SPEC §9.3, §10.

**Tasks**
- [ ] Run the campaign on the three apps chosen in Phase 6 (SPEC §9.3). Write `docs/CAMPAIGN.md` with anonymous labels.
- [ ] Fix every artifact the campaign finds, each with a test. If a fix changes ADR 0002's rules, update the ADR.
- [ ] Human step: send private reports for every real race, and note the dates outside the repo.
- [ ] CHANGELOG 1.0.0 and the README results section (counts only, no app names before fixes).
- [ ] Human step: `git tag -a v1.0.0 -m "raceproof 1.0.0" && git push origin v1.0.0`. Check the draft release and `gh attestation verify` on one archive, then publish it. Then move `v1`: `git tag -f v1 v1.0.0 && git push -f origin v1`. The human runs these; they're denied to Claude.
- [ ] Human step: record the demo video: `raceproof demo`, then `raceproof replay redeem-naive@2`, then the Markdown comment with its Mermaid diagram.

**Acceptance criteria:** the §9.3 gate passes; v1.0.0 is published with binaries, checksums and attestations; `go install github.com/nahoomg/raceproof/cmd/raceproof@v1.0.0` works on a clean machine.

**Verification (expected output)**
- `docs/CAMPAIGN.md`: at least 3 apps, at least 12 endpoints, every race reproduced 3 of 3, no race on an endpoint checked as protected.
- `gh release view v1.0.0`: not a draft, 6 archives and `checksums.txt`.

**Planned commits**
1. `docs: add campaign results`
2. `fix: …` (one per artifact found, if any)
3. `docs: prepare changelog and readme for 1.0.0`
