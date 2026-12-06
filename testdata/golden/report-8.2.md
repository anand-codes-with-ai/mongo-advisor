# mongo-advisor report

## Input

- Source: log mongod-8.2.log
- Window: 2026-11-29T06:29:42Z to 2026-12-06T12:11:39Z (173h41m57s)
- 27 operations in 23 query shapes (38 records read)
  - skipped 4: command namespace ($cmd)
  - skipped 2: internal namespace
  - skipped 1: truncated command
  - skipped 2: view or time-series collection
- 2 insert commands, counted as write load only
- Existing indexes: inferred from query plans in the log (only indexes some query used)

Limits of this data:

- Only operations slower than `slowms` (after `slowOpSampleRate` sampling) are
  logged or profiled, so counts are of recorded operations, not all traffic.
- The profiler and the log are per node. Queries served by other replica set
  members are not seen.

## Recommended indexes (10)

| # | Collection | Index | Impact (wasted reads) | Executions | Examined per result | Why | Current plan |
|---|---|---|---:|---:|---:|---|---|
| 1 | `advisor_test.orders` | `{ customerId: 1, status: 1 }` | 240074 | 2 | 7745 | COLLSCAN, examined 10x+ returned | `COLLSCAN`, `IXSCAN { status: 1 }` |
| 2 | `advisor_test.orders` | `{ region: 1, createdAt: 1 }` | 50016 | 2 | 157 | examined 10x+ returned, in-memory sort | `IXSCAN { region: 1 }` |
| 3 | `advisor_test.orders` | `{ region: 1, status: 1, total: -1 }` | 40192 | 1 | 4020 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |
| 4 | `advisor_test.orders` | `{ status: 1, createdAt: -1, total: 1 }` | 39776 | 1 | 796 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |
| 5 | `m7.ev` | `{ dev: 1, kind: 1 }` | 14943 | 5 | 374 | COLLSCAN, examined 10x+ returned | `COLLSCAN` |
| 6 | `m7.ev` | `{ kind: 1, dev: 1 }` | 5980 | 2 | 373 | COLLSCAN, count reads documents, not just index keys | `COLLSCAN` |
| 7 | `m7.ev` | `{ dev: 1, n: -1 }` | 2990 | 1 | 2991 | COLLSCAN, examined 10x+ returned, in-memory sort | `COLLSCAN` |
| 8 | `m6.items` | `{ a: 1 }` | 2000 | 1 | 2000 | COLLSCAN, count reads documents, not just index keys | `COLLSCAN` |
| 9 | `m6.items` | `{ s: 1 } collation {"locale":"en","strength":2}` | 1999 | 1 | 2000 | COLLSCAN, examined 10x+ returned | `COLLSCAN` |
| 10 | `m6.names` | `{ name: 1 }` | 1999 | 1 | 2000 | COLLSCAN, examined 10x+ returned | `COLLSCAN` |

Impact is the reads beyond what the operations needed, summed over the
executions seen: beyond the documents returned (find, aggregate), matched
(update) or deleted (delete). A count or distinct needs no document reads
at all with the right index. Impact is a ranking, not a guaranteed saving.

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

**5.** `m7.ev` `{ dev: 1, kind: 1 }` serves:

- `m7.ev delete {dev:eq,kind:eq}`
- `m7.ev delete {dev:eq}`
- `m7.ev update {dev:eq}`

**6.** `m7.ev` `{ kind: 1, dev: 1 }` serves:

- `m7.ev distinct {kind:eq} key{dev}`
- `m7.ev count {kind:eq}`

**7.** `m7.ev` `{ dev: 1, n: -1 }` serves:

- `m7.ev findAndModify {dev:eq} sort{n:-1}`

**8.** `m6.items` `{ a: 1 }` serves:

- `m6.items aggregate {a:eq} count`

**9.** `m6.items` `{ s: 1 } collation {"locale":"en","strength":2}` serves:

- `m6.items find {s:eq} collation{"locale":"en","strength":2}`

**10.** `m6.names` `{ name: 1 }` serves:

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
// 5. impact 14943
db.getSiblingDB("m7").getCollection("ev").createIndex({ "dev": 1, "kind": 1 })
// 6. impact 5980
db.getSiblingDB("m7").getCollection("ev").createIndex({ "kind": 1, "dev": 1 })
// 7. impact 2990
db.getSiblingDB("m7").getCollection("ev").createIndex({ "dev": 1, "n": -1 })
// 8. impact 2000
db.getSiblingDB("m6").getCollection("items").createIndex({ "a": 1 })
// 9. impact 1999
db.getSiblingDB("m6").getCollection("items").createIndex({ "s": 1 }, { name: "s_1_en_strength_2", collation: {"locale":"en","strength":2} })
// 10. impact 1999
db.getSiblingDB("m6").getCollection("names").createIndex({ "name": 1 })
```

## Not analyzed (3)

No index is suggested for these shapes; the reason is in parentheses.

| Shape | Executions | Wasted reads |
|---|---:|---:|
| `advisor_test.orders find unsupported($or)` | 1 | 15 |
| `m6.items find unsupported(hint)` | 1 | 903 |
| `m7.ev update unsupported(hint)` | 1 | 8 |

5 other shapes read under 100 wasted documents per execution with no in-memory sort.

## Existing index review

Skipped: needs --uri (listIndexes and $indexStats on every member).
