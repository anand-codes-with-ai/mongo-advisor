# mongo-advisor report

## Input

- Source: log mongod-7.0.log
- Window: 2026-11-29T06:29:27Z to 2026-12-06T11:39:45Z (173h10m18s)
- 17 operations in 15 query shapes (23 records read)
  - skipped 2: internal namespace
  - skipped 1: truncated command
  - skipped 1: unsupported command insert
  - skipped 2: view or time-series collection
- Existing indexes: inferred from query plans in the log (only indexes some query used)

Limits of this data:

- Only operations slower than `slowms` (after `slowOpSampleRate` sampling) are
  logged or profiled, so counts are of recorded operations, not all traffic.
- The profiler and the log are per node. Queries served by other replica set
  members are not seen.

## Recommended indexes (7)

| # | Collection | Index | Impact (wasted reads) | Executions | Examined per returned | Why | Current plan |
|---|---|---|---:|---:|---:|---|---|
| 1 | `advisor_test.orders` | `{ customerId: 1, status: 1 }` | 240074 | 2 | 7745 | COLLSCAN, examined 10x+ returned | `COLLSCAN`, `IXSCAN { status: 1 }` |
| 2 | `advisor_test.orders` | `{ region: 1, createdAt: 1 }` | 50016 | 2 | 157 | examined 10x+ returned, in-memory sort | `IXSCAN { region: 1 }` |
| 3 | `advisor_test.orders` | `{ region: 1, status: 1, total: -1 }` | 40192 | 1 | 4020 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |
| 4 | `advisor_test.orders` | `{ status: 1, createdAt: -1, total: 1 }` | 39776 | 1 | 796 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |
| 5 | `m6.items` | `{ a: 1 }` | 2000 | 1 | 2000 | COLLSCAN, count reads documents, not just index keys | `COLLSCAN` |
| 6 | `m6.items` | `{ s: 1 } collation {"locale":"en","strength":2}` | 1999 | 1 | 2000 | COLLSCAN, examined 10x+ returned | `COLLSCAN` |
| 7 | `m6.names` | `{ name: 1 }` | 1999 | 1 | 2000 | COLLSCAN, examined 10x+ returned | `COLLSCAN` |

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

**5.** `m6.items` `{ a: 1 }` serves:

- `m6.items aggregate {a:eq} count`

**6.** `m6.items` `{ s: 1 } collation {"locale":"en","strength":2}` serves:

- `m6.items find {s:eq} collation{"locale":"en","strength":2}`

**7.** `m6.names` `{ name: 1 }` serves:

- `m6.names find {name:eq}`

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
// 5. impact 2000
db.getSiblingDB("m6").getCollection("items").createIndex({ "a": 1 })
// 6. impact 1999
db.getSiblingDB("m6").getCollection("items").createIndex({ "s": 1 }, { name: "s_1_en_strength_2", collation: {"locale":"en","strength":2} })
// 7. impact 1999
db.getSiblingDB("m6").getCollection("names").createIndex({ "name": 1 })
```

## Not analyzed (2)

No index is suggested for these shapes; the reason is in parentheses.

| Shape | Executions | Wasted reads |
|---|---:|---:|
| `advisor_test.orders find unsupported($or)` | 1 | 15 |
| `m6.items find unsupported(hint)` | 1 | 903 |

4 other shapes read under 100 wasted documents per execution with no in-memory sort.

## Existing index review

Skipped: needs --uri (listIndexes and $indexStats on every member).
