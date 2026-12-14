# 0002: What counts as the same final state

- **Status:** accepted
- **Date:** 2026-12-14

## Context
The comparison with the serial states decides every result. If it's too strict, natural variation looks like a race: timestamps, generated IDs, and sequence values taken by a transaction that rolled back. If it's too loose, real races hide. Other signals are tempting but wrong: in the planning prototype, request 2 waited for request 1's row lock and still wrote a duplicate order.

## Decision
These are the rules (SPEC §6.5). Two have settings:
- The state is every ordinary and partitioned table in the configured schemas, minus `compare.ignore_tables`, without generated columns.
- Surrogate columns (identity, `nextval` defaults, and foreign keys to them) are placeholders. `compare.exact_ids = true` compares them by value.
- Noise columns are masked: a column whose values differ between two identical one-at-a-time runs. So are the `compare.ignore_columns`.
- Rows compare as multisets. A run is `same` when its state equals a serial state; otherwise it differs.
- HTTP statuses are shown but never decide. Lock waits are recorded but never decide.
- A difference counts as a race only when every confirmation run differs too. Anything less is `flaky`.

## Consequences
- Easier: IDs, timestamps and rollbacks don't raise false alarms, and every race reproduces.
- Harder: by default, some real races stay hidden: one that only changes a surrogate value (an order attached to the wrong user ID), or only a noise column, or only the response. Users can tighten the settings, and the statuses are still in the report.
- The Phase 8 campaign tests these rules on real apps. An artifact found there changes this ADR, not just the code.
