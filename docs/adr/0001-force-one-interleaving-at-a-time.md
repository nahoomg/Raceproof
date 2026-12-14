# 0001: Force one interleaving at a time instead of flooding the endpoint

- **Status:** accepted
- **Date:** 2026-12-14

## Context
The usual ways to look for request races don't explain what they find. Load tools and race scripts send many requests at once and hope that two land in the same few milliseconds. When they do, the run can't be repeated on demand, and nobody can say which statements interleaved. Static rules read the code and guess. A trust tool needs evidence that anyone can rerun.

## Decision
raceproof controls the schedule at SQL statement boundaries through its proxy. For each boundary k in request 1's trace, it holds request 1 there, runs request 2 to completion, and releases request 1. That's one hold per run, a preemption bound of 1 in model-checking terms, so an endpoint with n statements needs n−1 runs per direction, plus confirmations. A run proves a race only by its final database state (ADR 0002).

## Consequences
- Easier: every finding is deterministic, explainable statement by statement, and replayable with one command. The cost is small and predictable. It works for any backend language, because the proxy only sees the wire protocol.
- Harder: some races are out of reach: those that need three requests or holds at two points, races within a single statement, state outside Postgres, and requests that use two connections in parallel (only one is held).
- Revisit if the Phase 8 campaign finds races, by other means, that a search with two hold points per run would have caught.
