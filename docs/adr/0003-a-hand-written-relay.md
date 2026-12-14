# 0003: A hand-written relay instead of a protocol library

- **Status:** accepted
- **Date:** 2026-12-14

## Context
pgx ships `pgproto3`, which decodes and encodes every protocol message, and proxies are often built on it. A proxy that decodes and re-encodes, though, can change bytes it doesn't understand. It needs authentication state to decode SASL messages, buffers whole messages, and depends on the library for protocol 3.2 details such as the longer BackendKeyData secret in Postgres 18. raceproof only needs to observe about ten message types, and must not alter anything.

## Decision
The relay frames messages itself (a type byte and a length), decodes only the types listed in SPEC §6.1, forwards every byte unchanged, and streams all other types. pgx is still used for the admin connection and in tests.

## Consequences
- Easier: the relay is byte-exact by construction (AC1.2), needs no authentication state, works with protocol 3.2, and uses little memory. The planning prototype relayed SCRAM-SHA-256 authentication and both query protocols on Postgres 16 this way.
- Harder: raceproof owns a small decoder for a few message bodies. It's covered by fuzz tests.
- Revisit if raceproof ever needs to rewrite traffic, for example to terminate TLS.
