# Research notes (checked Dec 14, 2026)

## Is the problem real?
- **Real bugs, studied.** An Ohio State study collected 93 real-world concurrency bugs from open-source database applications and examined their consequences, root causes and fixes. https://par.nsf.gov/servlets/purl/10431671
- **A concrete case.** Moodle bug MDL-59854: a handler checks whether a subscription exists in one transaction and inserts it in another, so two concurrent requests create duplicate subscriptions without any error. It opens the paper "Transactions Make Debugging Easy". https://arxiv.org/pdf/2212.14161
- **Practitioners keep writing about it.** Recent write-ups cover lost updates between two browser tabs (https://dev.to/ahmed_mahmoud360/why-two-tabs-silently-overwrote-each-other-field-notes-on-lost-updates-version-columns-and-etags-1gem) and races that shipped to .NET production, with the advice to "test concurrency by forcing it" (https://dev.to/kirandeepjassalcrypto/7-race-conditions-that-shipped-to-net-production-lost-updates-toctou-dbcontext-threading--3l7e).

## Existing tools and research
- **RACEDB** (research) detects and verifies request races in database-backed web apps, comparing serialized and concurrent executions. It's the closest method to raceproof's, and it isn't a maintained product. [Likely] https://par.nsf.gov/servlets/purl/10617180
- **IsoDiff** (VLDB 2020) debugs anomalies caused by weak isolation, evaluated on TPC-C and seven open-source applications. **IsoBugView** (VLDB 2022) adds an interactive interface. Research. https://par.nsf.gov/servlets/purl/10227054 and https://par.nsf.gov/servlets/purl/10402624
- **MonkeyDB** (OOPSLA 2021) is a mock storage system for testing applications under weak isolation; **Clotho** generates tests for serializability violations in Java applications; **MTC** (2025) checks the isolation guarantees of databases themselves. Research. https://www.lix.polytechnique.fr/~cenea/papers/oopsla21.pdf, https://www.cs.purdue.edu/homes/bendy/Clotho/Clotho.pdf, https://arxiv.org/html/2504.02344v1
- **pg-interleave** (a DEV post from November 2026) is a Postgres proxy that a hand-written test drives: it pauses a matching query so the test can force an interleaving, and it has a fuzzer. https://dev.to/alt-f6/postgres-race-conditions-live-in-a-window-of-a-few-milliseconds-5dbm
- **cguard / ConcurrencyGuard** (November 2026) flags unsafe Python code with static rules and suggests fixes in pull requests, with a pytest barrier test. Python only. https://concurrencyguard.dev/
- **race-the-web** sends concurrent requests to look for races, black-box, with an API for CI. Its last release is more than four years old. https://github.com/TheHackerDev/race-the-web
- Security tools such as Burp Suite's single-packet attack send tightly synchronized requests to exploit limit-overrun races. They're aimed at attackers testing other people's apps, and they don't explain the database state. [Likely]

## Why build it anyway
- I found no maintained tool that needs no test code, works for any backend language, forces interleavings at statement boundaries, proves a race by comparing final states with serial runs, and adds a replay command and a likely fix, in CI. [Likely]
- The hard part is engineering: a byte-exact wire relay, controlled scheduling, an exact snapshot and restore, and a comparison that tolerates natural noise.
- It extends the portfolio's thread from Lockstep: both prove a bug with a reproducible counterexample instead of a guess.

## Risks
- The space is getting crowded: two related tools appeared in the last two months. Speed and the quality of the proof matter more than the idea.
- Apps that keep state outside Postgres, or that pipeline queries, reduce what raceproof can see.
- Real apps can be slow to start and awkward to log in to, which makes the campaign the riskiest part of the schedule.
- Findings in other people's apps are security bugs. Private disclosure comes first, which can delay naming them in posts.

## Stack sources
- Go 1.27 release notes: https://go.dev/doc/go1.27 (released Aug 19, 2026; 1.27.4 is current).
- pgx v5.13.0: the latest version `go get` resolved on Dec 14, 2026; it requires Go 1.25 or later.
- PostgreSQL 19, released Nov 19, 2026: https://www.postgresql.org/about/news/postgresql-19-released-3449/
- GoReleaser v2.19 (Nov 4, 2026): https://www.goreleaser.com/blog
- golangci-lint v2 changelog: https://golangci-lint.run/docs/product/changelog/
