<!-- raceproof-report -->
## raceproof: 1 endpoint with a race, out of 4

| Endpoint | Verdict | Interleavings |
|---|---|---|
| `redeem-naive` | ❌ race at hold points 2, 3, 4 | 4 |
| `redeem-locked` | ✅ no race found in 2 interleavings | 2 |
| `apply-coupon` | ⚠️ inconclusive: request-timeout at hold point 2 | 2 |
| `export` | ⏭️ skipped: budget | 0 |

### ❌ `redeem-naive`: race at hold point 2
Request 1 was held after statement 2, `SELECT balance_cents FROM gift_cards WHERE code = ?`. One at a time, the statuses are 200 and 409. Interleaved, they're 200 and 200, in 3 runs out of 3.

| Table | One at a time | Interleaved |
|---|---|---|
| `public.orders` | 1 row | 2 rows |

```mermaid
sequenceDiagram
  participant R1 as Request 1
  participant DB as Postgres
  participant R2 as Request 2
  R1->>DB: begin
  R1->>DB: SELECT balance_cents FROM gift_cards WHERE code = ?
  Note over R1: held by raceproof
  R2->>DB: begin
  R2->>DB: SELECT balance_cents FROM gift_cards WHERE code = ?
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

**Likely fix (H1):** lock the row you read, with `SELECT ... FOR UPDATE` in the same transaction, or make the change one atomic statement: `UPDATE gift_cards SET balance_cents = balance_cents - $1 WHERE ... AND balance_cents >= $1`.

Also a race at hold points 3, 4.

Replay it locally: `raceproof replay redeem-naive@2`

<sub>raceproof 1.0.0 · "No race found" means none of the interleavings raceproof tried changed the outcome. It isn't a guarantee.</sub>
