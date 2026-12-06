# mongo-advisor report

## Input

- Source: system.profile on the connected node
- 0 operations in 0 query shapes (0 records read)
- Existing indexes: listIndexes on the connected node

Limits of this data:

- Only operations slower than `slowms` (after `slowOpSampleRate` sampling) are
  logged or profiled, so counts are of recorded operations, not all traffic.
- The profiler and the log are per node. Queries served by other replica set
  members are not seen.

## Recommended indexes (1)

| # | Collection | Index | Impact (wasted reads) | Executions | Examined per result | Why | Current plan |
|---|---|---|---:|---:|---:|---|---|
| 1 | `shop.orders` | `{ status: 1, date: -1 }` | 1000 | 10 | 0 | COLLSCAN | - |

Impact is the reads beyond what the operations needed, summed over the
executions seen: beyond the documents returned (find, aggregate), matched
(update) or deleted (delete). A count or distinct needs no document reads
at all with the right index. Impact is a ranking, not a guaranteed saving.

**1.** `shop.orders` `{ status: 1, date: -1 }` serves:


### Commands

Review before running. mongo-advisor never creates indexes itself. Building an
index on a large collection takes time and I/O: plan it (rolling builds on
replica sets), and check the new plan with `explain()` afterwards. Every index
also slows writes to its collection.

```js
// 1. impact 1000
db.getSiblingDB("shop").getCollection("orders").createIndex({ "status": 1, "date": -1 })
```

0 other shapes read under 100 wasted documents per execution with no in-memory sort.

## Existing index review

Members read for `$indexStats`:

- `db1:27017` PRIMARY
- `db2:27017` SECONDARY

### Redundant indexes (2)

Each is a prefix of a longer index, which can serve the same queries.

| Collection | Index | Covered by |
|---|---|---|
| `shop.orders` | `customer_1` `{ customer: 1 }` | `customer_1_date_-1` `{ customer: 1, date: -1 }` |
| `shop.orders` | `status_1` `{ status: 1 }` | recommendation #1 `{ status: 1, date: -1 }`, once created |

### Unused indexes (2)

No operations on any member for at least 7d 0h.

| Collection | Index | Observed for | Ops per member |
|---|---|---|---|
| `shop.orders` | `coupon_1` `{ coupon: 1 }` | 30d 0h | `db1:27017`: 0, `db2:27017`: 0 |
| `shop.orders` | `old_1` `{ old: 1 }` (hidden) | 30d 0h | `db1:27017`: 0, `db2:27017`: 0 |

### Not enough data yet (1)

No operations seen, but some member has counted for less than 7d 0h (stats
reset on restart). Re-run later before deciding.

| Collection | Index | Observed for | Ops per member |
|---|---|---|---|
| `shop.orders` | `promo_1` `{ promo: 1 }` | 3d 0h | `db1:27017`: 0, `db2:27017`: 0 |

### Kept despite no use (1)

| Collection | Index | Why kept |
|---|---|---|
| `shop.orders` | `sku_1` `{ sku: 1 }` | no reads, but it enforces uniqueness |

### Drop commands

Commented out on purpose. Hide first (reversible with `unhideIndex`), watch
for slower queries for a while, then drop.

```js
// shop.orders customer_1: redundant with customer_1_date_-1
// db.getSiblingDB("shop").getCollection("orders").hideIndex("customer_1")
// db.getSiblingDB("shop").getCollection("orders").dropIndex("customer_1")
// shop.orders status_1: redundant once recommendation #1 exists: create it first
// db.getSiblingDB("shop").getCollection("orders").hideIndex("status_1")
// db.getSiblingDB("shop").getCollection("orders").dropIndex("status_1")
// shop.orders coupon_1: unused for 30d 0h
// db.getSiblingDB("shop").getCollection("orders").hideIndex("coupon_1")
// db.getSiblingDB("shop").getCollection("orders").dropIndex("coupon_1")
// shop.orders old_1: unused for 30d 0h
// db.getSiblingDB("shop").getCollection("orders").dropIndex("old_1")
```
