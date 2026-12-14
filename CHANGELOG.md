# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- `raceproof check`: for each endpoint, records the request's SQL through a Postgres wire-protocol proxy, then holds request 1 after each statement while request 2 runs. Final database states are compared with the one-at-a-time states, and every difference is confirmed by reruns.
- Results per hold point: `same`, `race`, `flaky` and `inconclusive` (with reason codes). Endpoint verdicts: `race`, `no-race-found`, `inconclusive` and `skipped`.
- Reports:
  - Text, with colour on a terminal.
  - JSON, schema 1, also written to `.raceproof/last.json`.
  - A Markdown PR comment with Mermaid timelines.
  - Secret headers, the database password and SQL literals are redacted.
- Likely-fix hints H1–H4, and `raceproof replay ID` to run one interleaving again with its timeline.
- `--fail-on race|inconclusive|never`, `--budget`, `--confirm`, `--endpoint`, `--show-values`, `--write`, `--json`.
- `raceproof trace`, `raceproof init`, `raceproof version`.
- `raceproof demo`: a gift-card shop with seven endpoints, run through raceproof on a temporary cluster or `--db`.
- Safety guards:
  - Loopback databases only, unless `--allow-remote-db`.
  - A superuser check before snapshot resets.
  - A size guard.
  - A truncation notice before the first reset.
  - A loopback-only proxy.
- The app's process group is stopped on every exit path, including SIGINT and SIGTERM.
- A composite GitHub Action that writes the job summary, sets a `verdict` output, keeps one sticky PR comment, and refuses `pull_request_target`.
- GoReleaser config and a release workflow with build provenance.
