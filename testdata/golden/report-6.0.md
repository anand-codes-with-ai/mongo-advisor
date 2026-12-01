# mongo-advisor report

## Input

- Source: log `mongod-6.0.log`
- Window: 2026-11-29T06:29:12Z to 2026-11-29T06:29:19Z (7s)
- 11 operations in 9 query shapes (15 records read)
  - skipped 2: internal namespace
  - skipped 1: truncated command
  - skipped 1: unsupported command insert
- Existing indexes: inferred from query plans in the log (only indexes some query used)

Limits of this data:

- Only operations slower than `slowms` (after `slowOpSampleRate` sampling) are
  logged or profiled, so counts are of recorded operations, not all traffic.
- The profiler and the log are per node. Queries served by other replica set
  members are not seen.

## Recommended indexes (4)

| # | Collection | Index | Impact (wasted reads) | Executions | Examined per returned | Why | Current plan |
|---|---|---|---:|---:|---:|---|---|
| 1 | `advisor_test.orders` | `{ customerId: 1, status: 1 }` | 240074 | 2 | 7745 | COLLSCAN, examined 10x+ returned | `COLLSCAN`, `IXSCAN { status: 1 }` |
| 2 | `advisor_test.orders` | `{ region: 1, createdAt: 1 }` | 50016 | 2 | 157 | examined 10x+ returned, in-memory sort | `IXSCAN { region: 1 }` |
| 3 | `advisor_test.orders` | `{ region: 1, status: 1, total: -1 }` | 40192 | 1 | 4020 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |
| 4 | `advisor_test.orders` | `{ status: 1, createdAt: -1, total: 1 }` | 39776 | 1 | 796 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |

Impact is the reads beyond what the queries returned, summed over the
executions seen. It is a ranking, not a guaranteed saving.

**1.** `advisor_test.orders` `{ customerId: 1, status: 1 }` serves:

- `advisor_test.orders find {customerId:eq,status:eq}`
- `advisor_test.orders find {customerId:eq}`

**2.** `advisor_test.orders` `{ region: 1, createdAt: 1 }` serves:

- `advisor_test.orders find {createdAt:range,region:eq}`
- `advisor_test.orders find {region:eq} sort{createdAt:1}`

**3.** `advisor_test.orders` `{ region: 1, status: 1, total: -1 }` serves:

- `advisor_test.orders aggregate {region:eq,status:eq} sort{total:-1}`

**4.** `advisor_test.orders` `{ status: 1, createdAt: -1, total: 1 }` serves:

- `advisor_test.orders find {status:eq,total:range} sort{createdAt:-1}`

### Commands

Review before running. mongo-advisor never creates indexes itself. Building an
index on a large collection takes time and I/O: plan it (rolling builds on
replica sets), and check the new plan with `explain()` afterwards. Every index
also slows writes to its collection.

```js
// 1. impact 240074
db.getSiblingDB("advisor_test").getCollection("orders").createIndex({ "customerId": 1, "status": 1 })
// 2. impact 50016
db.getSiblingDB("advisor_test").getCollection("orders").createIndex({ "region": 1, "createdAt": 1 })
// 3. impact 40192
db.getSiblingDB("advisor_test").getCollection("orders").createIndex({ "region": 1, "status": 1, "total": -1 })
// 4. impact 39776
db.getSiblingDB("advisor_test").getCollection("orders").createIndex({ "status": 1, "createdAt": -1, "total": 1 })
```

## Not analyzed (1)

v0.1 does not build indexes for these query forms.

| Shape | Executions | Wasted reads |
|---|---:|---:|
| `advisor_test.orders find unsupported($or)` | 1 | 15 |

2 other shapes read under 100 wasted documents per execution with no in-memory sort.

## Existing index review

Skipped: needs --uri (listIndexes and $indexStats on every member).
