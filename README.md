# shared-cost-attribution

Per-tenant cost attribution for one model call, an in-memory daily ledger, and
an HTTP handler (`POST /attribute`, `GET /report/{day}`). Go 1.27 standard
library only.

```
go test -race ./...
go run ./cmd/attribution-server -addr :8080
```

## Attribution rules

Prices are integers in **cost points** (the ledger's smallest unit):
input 3 points/token, output 15 points/token.

**Input** cost is `Σ segment tokens × 3`. It is split by the tokens each tenant
owns, after merging all of one tenant's segments into a single weight. That
merge is what makes the split exact: a tenant's input part is simply
`tenant_tokens × 3`, so there is no rounding and no fractional residue, ever.

**Output** cost is `output_tokens × 15`. The caller bears a base share of
`⌊output × 40 / 100⌋` — integer division, i.e. floored. The remainder
(`output − base`) is split across the owners of the referenced segments, with
each tenant's weight being the tokens of its **distinct** referenced segments
(a segment cited five times still counts once). If the reference list is empty
or absent, the whole remainder stays with the caller. A caller's own referenced
segment participates in the weighting like any other; the points it earns stay
with the caller. That a tenant's total can be the sum of two independently
computed parts is why the split is done per-tenant and never re-derived later.

### Why 40% is floored, and how fractional remainders are settled

The caller bears 40% of the output flatly, and its exact share is floored. This
keeps the caller's compensation deterministic and independent of who was
cited, and it makes the residual pool an integer that can be apportioned
exactly. The other 60% is split by the **largest-remainder method**: every
tenant first receives the integer part of its exact share, then the leftover
points are handed out one at a time, largest fractional part first, ties
broken by tenant name in lexicographic order. The leftover is always smaller
than the number of tenants, so the loop is bounded and the shares always sum
to the pool exactly.

The trade-off is the classic one: floor-first plus largest-remainder is a
deterministic, order-independent allocation that never loses or invents a
point, at the cost of giving the last few points to whichever tenant happens to
have the largest residue. A pure percentage split would instead carry a
fractional balance forever; rounding each share independently (round-half-up)
would not guarantee the parts sum to the total, which is the hard requirement
here ("账上一分都不能多也不能少"). Floored 40% also means the caller keeps the
sub-point remainder when `output × 40 / 100` is not an integer, and the
referenced tenants split the rest.

All apportionment arithmetic uses `math/big`: `amount × weight` can exceed
64 bits (both factors are bounded by 10¹⁰-ish and the product by ~10²³), and
the intermediate must not wrap. Results are converted back to `int64` only after
they have been proven to fit.

### Validation (422, nothing recorded)

A call is rejected unless: caller non-empty; every segment tenant non-empty;
every segment token count is in `(0, 10¹⁰]`; output tokens is in `[0, 10¹⁰]`;
segment ids are unique within the call; every referenced id exists; there is at
least one segment (total prompt tokens > 0). A missing segment list and an
empty reference list are both treated as described above. A rejected call does
**not** consume its request id, so it may be resubmitted after fixing the input.

A request id that was already committed returns 409 and leaves the ledger
untouched.

## Ledger

State lives in memory, keyed by UTC day where `day = unix_seconds / 86400`
(integer division; 86399 is day 0 and 86400 is day 1).

The ledger stores **each call's already-computed tenant breakdown** (id →
result) and the day totals. A day report is the sum, tenant by tenant, of those
stored results, plus the call count. It deliberately does not merge the day's
tokens and recompute the day in one pass: rounding happens per call, so
re-aggregating would land on different tenant numbers for the same total. The
acceptance data demonstrates this — example 1 plus example 2 on one day report
`A 3300, B 3976, C 2375, D 204`; folding their segments and references into a
single synthetic call yields `A 3342, B 3537, C 2541, D 435` instead, even
though the grand total (9855) is the same. Keeping the per-call result is also
what makes a report cheap and exact, and what lets a request id map to its
stored result.

Concurrency: each call's tenant totals, its call count, and its request-id
record are written under one lock, so a concurrent `Report` sees either the
whole call or none of it (never a half-written tenant set). Request ids are
reserved before the ledger commit (validation runs first, so failures don't
consume the id). Two simultaneous submissions of the same id race on the
reservation: exactly one wins and records, the other gets 409, and the ledger
grows once. The tests pin these interleavings with checkpoints around the
reservation.

## API

`POST /attribute` takes:

```json
{
  "request_id": "r1",
  "caller": "A",
  "timestamp": 0,
  "segments": [
    {"id": "sys", "tenant": "A", "tokens": 200},
    {"id": "s1",  "tenant": "B", "tokens": 300},
    {"id": "s2",  "tenant": "C", "tokens": 250},
    {"id": "s3",  "tenant": "B", "tokens": 150},
    {"id": "q",   "tenant": "A", "tokens": 100}
  ],
  "output_tokens": 400,
  "references": ["s1", "s2", "s3", "s1"]
}
```

and returns 200 with the call fields echoed verbatim, tenants in lexicographic
order (the caller is always listed, even when its total is 0), and the call
total:

```json
{
  "request_id": "r1", "caller": "A", "timestamp": 0, ... echoed fields ...,
  "tenants": [
    {"tenant": "A", "input": 900,  "output": 2400, "total": 3300},
    {"tenant": "B", "input": 1350, "output": 2314, "total": 3664},
    {"tenant": "C", "input": 750,  "output": 1286, "total": 2036}
  ],
  "total_cost": 9000
}
```

`GET /report/{day}` returns the day's per-tenant totals and call count:

```json
{"day": 0, "call_count": 2,
 "tenant_costs": [
   {"tenant": "A", "total": 3300}, {"tenant": "B", "total": 3976},
   {"tenant": "C", "total": 2375}, {"tenant": "D", "total": 204}]}
```

The response carries no prompt text (segments are echoed by id/tenant/tokens
only; the record never includes text). The log records only the request id and
the per-tenant totals, never segment content.
