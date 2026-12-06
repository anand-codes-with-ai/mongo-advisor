# mongo-advisor

An index advisor for self-hosted MongoDB. It reads what your workload actually
did, from `system.profile` or mongod's JSON slow-query log, and tells you which
indexes to create and which to drop, with the commands to do it.

- **Deterministic.** The same input always gives the same report. No LLM, no
  sampling, no guessing.
- **One static binary.** No dependencies. Works on air-gapped hosts. Log
  analysis needs no database connection.
- **Read-only.** It never creates, hides or drops an index. It prints the
  commands; you decide.

MongoDB's own Performance Advisor is only available in Atlas (M10 and up) and in
the paid Ops Manager / Cloud Manager. The open-source alternatives are
experimental, unmaintained heuristics, LLM-based, or analyze logs without
suggesting indexes, and many log tools stopped working when MongoDB 4.4
switched to structured JSON logs. mongo-advisor is meant to fill that gap for
self-hosted replica sets and standalone servers.

## Install

One static binary, no dependencies. Pick one:

- **Binary** for Linux, macOS or Windows (amd64/arm64) from the
  [releases page](https://github.com/anand-codes-with-ai/mongo-advisor/releases).
  Check it against `checksums.txt`.
- **Debian/Ubuntu or RHEL/Rocky/Fedora:** the `.deb` or `.rpm` from the same
  page, then `sudo apt install ./mongo-advisor_*.deb` or
  `sudo dnf install ./mongo-advisor-*.rpm`.
- **Docker** (linux/amd64, linux/arm64; distroless, non-root):

  ```sh
  docker run --rm ghcr.io/anand-codes-with-ai/mongo-advisor scan --uri "$MONGODB_URI"
  # a log through stdin
  docker logs my-mongod 2>&1 | docker run --rm -i ghcr.io/anand-codes-with-ai/mongo-advisor scan --log -
  # a log file on the host
  docker run --rm -v /var/log/mongodb:/logs:ro ghcr.io/anand-codes-with-ai/mongo-advisor scan --log /logs
  ```

  To reach a mongod on the Docker host, use `host.docker.internal` (Docker
  Desktop) or `--network host` (Linux). The image runs as user 65532; mongod
  logs are often readable only by their owner, so add `--user 0` to the
  mounted-log command if it reports "permission denied".
- **Go 1.25+:**

  ```sh
  go install github.com/anand-codes-with-ai/mongo-advisor/cmd/mongo-advisor@latest
  ```

## Quick start

```sh
# Check the connection, permissions, profiler and log location first
mongo-advisor doctor --uri 'mongodb://advisor:...@db1,db2,db3/?replicaSet=rs0'

# Offline: analyze slow-query logs. A file, a directory (all its files), a
# glob or - for stdin; rotated and gzip files are fine.
mongo-advisor scan --log /var/log/mongodb/

# From a container or a pod (timestamp prefixes are fine)
docker logs mongo 2>&1 | mongo-advisor scan --log -
kubectl logs mongo-0 --since=24h | mongo-advisor scan --log -

# Live: read system.profile, list indexes, and review index usage on every member.
# The URI may come from $MONGODB_URI, keeping the password out of shell history.
export MONGODB_URI='mongodb://advisor:...@db1,db2,db3/?replicaSet=rs0'
mongo-advisor scan

# Both: the workload from logs, index facts from the connection
mongo-advisor scan --log mongod.log --uri 'mongodb://...'

# Only the incident window
mongo-advisor scan --log mongod.log --since 2026-12-01T09:00:00Z --until 2026-12-01T11:00:00Z

# A mongosh script to review and run; or JSON for tooling
mongo-advisor scan --log mongod.log --format script --out indexes.js
mongo-advisor scan --log mongod.log --format json --out report.json

# In CI: exit 3 when a recommendation reaches an impact
mongo-advisor scan --log mongod.log --fail-on 100000
```

With `$MONGODB_URI` set, `--log` scans also connect, to list indexes.

Only operations slower than `slowms` reach the log or the profiler. For a short
analysis window you can lower the threshold, for example
`db.setProfilingLevel(1, { slowms: 20 })`; mind the extra log volume.

| Flag | Default | Meaning |
|---|---|---|
| `--log PATH` | | logv2 file, directory, glob or `-` (stdin); gzip ok; repeatable |
| `--uri URI` | `$MONGODB_URI` | connection: reads `system.profile` (without `--log`), lists indexes, reviews index usage |
| `--member NAME=ADDR` | | dial replica set member NAME (as the set config names it) at ADDR, for names only the cluster resolves; repeatable |
| `--since T`, `--until T` | | only operations in this window: RFC 3339 time or a duration ago (`24h`) |
| `--db NAME` | all with profiling on | databases to read, repeatable (with `--uri` alone) |
| `--min-waste N` | 100 | recommend only for queries averaging at least N wasted reads per execution (or any in-memory sort) |
| `--min-window D` | `168h` | index usage observed for less than this on any member is "not enough data", never "unused" |
| `--max-shapes N` | 50000 | analyze at most N distinct query shapes; operations of further new shapes are counted, not analyzed (0: no cap) |
| `--format` | `markdown` | `markdown`, `json`, or `script` (mongosh commands only; drops commented out) |
| `--fail-on N` | 0 (off) | exit 3 when a recommendation's impact is at least N |
| `--out FILE` | stdout | write the report to a file |

## Example

Report excerpt for the deliberately bad test workload in `deploy/` (MongoDB
8.2, 3-member replica set):

```markdown
## Recommended indexes (4)

| # | Collection | Index | Impact (wasted reads) | Executions | Examined per returned | Why | Current plan |
|---|---|---|---:|---:|---:|---|---|
| 1 | `advisor_test.orders` | `{ customerId: 1, status: 1 }` | 11999902 | 100 | 9804 | COLLSCAN, examined 10x+ returned | `COLLSCAN`, `IXSCAN { status: 1 }` |
| 2 | `advisor_test.orders` | `{ region: 1, createdAt: 1 }` | 2497872 | 50 | 2498 | examined 10x+ returned, in-memory sort | `IXSCAN { region: 1 }` |
| 3 | `advisor_test.orders` | `{ region: 1, status: 1, total: -1 }` | 2000253 | 50 | 4001 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |
| 4 | `advisor_test.orders` | `{ status: 1, createdAt: -1, total: 1 }` | 1997673 | 50 | 800 | examined 10x+ returned, in-memory sort | `IXSCAN { status: 1 }` |

### Redundant indexes (2)

| Collection | Index | Covered by |
|---|---|---|
| `advisor_test.orders` | `region_1` `{ region: 1 }` | recommendation #2 `{ region: 1, createdAt: 1 }`, once created |
| `advisor_test.orders` | `status_1` `{ status: 1 }` | recommendation #4 `{ status: 1, createdAt: -1, total: 1 }`, once created |
```

The full report also has the `createIndex` commands, commented-out
`hideIndex`/`dropIndex` commands, unused indexes with usage per member, and the
query shapes it could not analyze.

## Results on the test workload

The integration test runs the workload, applies exactly the recommended
indexes, runs the workload again and measures. Collections: 200,000 orders,
20,000 users and 50,000 events. Each query shape runs 50 times. Measured in CI
(GitHub-hosted Ubuntu runner), from `system.profile`. "Examined" is the larger
of keys and documents examined.

| Query shape | Examined per execution | ms per execution, before (6.0 / 7.0 / 8.0) | after |
|---|---|---|---|
| `orders find {customerId:eq}` | 200,000 → 21 | 62.3 / 87.3 / 91.8 | < 1 |
| `orders find {customerId:eq,status:eq}` | 40,022 → 3 | 43.8 / 54.6 / 50.4 | < 1 |
| `orders find {region:eq} sort{createdAt:1}` | 49,977 → 20 | 53.2 / 65.0 / 59.2 | < 1 |
| `orders find {status:eq,total:range} sort{createdAt:-1}` | 40,003 → 90 | 47.3 / 57.4 / 53.1 | < 1 |
| `orders aggregate {region:eq,status:eq} sort{total:-1}` | 40,015 → 10 | 49.8 / 72.0 / 54.9 | < 1 |
| `orders aggregate {customerId:eq} count` (`countDocuments`) | 200,000 → 20 (COUNT_SCAN) | 62.7 / 85.9 / 55.3 | < 1 |
| `orders find` with `$or` of two branches | 200,000 → 667 (one index per branch) | 90.1 / 118.1 / 147.5 | 1.1 |
| `users find {username:eq}` with a case-insensitive collation | 20,000 → 1 | 7.3 / 10.9 / 9.0 | < 1 |
| `events update {deviceId:eq}` | 50,000 → 10 | 26.8 / 36.3 / 34.9 | < 1 |
| `events delete {deviceId:eq,kind:eq}` | 49,755 → 0 | 25.8 / 23.8 / 25.7 | < 1 |
| `events findAndModify {deviceId:eq} sort{ts:-1}` | 49,500 → 1 | 24.1 / 29.0 / 27.1 | < 1 |
| `events count {kind:eq}` | 49,500 → 992 keys, 0 documents (COUNT_SCAN) | 18.0 / 21.7 / 24.1 | < 1 |
| `events distinct deviceId {kind:eq}` | 49,500 → 99 (DISTINCT_SCAN) | 15.2 / 22.6 / 22.2 | < 1 |

Every in-memory sort is gone, and a second analysis recommends nothing more.
This is a **synthetic** workload built to have these problems. It shows the
advisor finds and fixes them; it is not a benchmark of your system.

Log reading streams and uses every core: about 210–240 MB/s on an 11-core
laptop, with memory flat at a few hundred MB regardless of log size (a 3.2 GB
log took 15 s).

## How it works

1. **Read** slow operations from the log (message id 51803) or
   `system.profile`: `find`, `aggregate`, update and delete statements
   (including 8.0+ `bulkWrite`), `findAndModify`, `count` and `distinct`. A
   `getMore` counts toward the query that opened its cursor. Inserts have no
   filter; they are counted as write load only.
2. **Normalize** each into a *query shape*: collection, the fields it filters
   on and how (`eq`, `in`, `range`, `other`), its sort and its collation.
   Values are dropped. A prefix regex (`/^abc/`) is a range; other regexes,
   `$ne`, `$nin` and `$exists` are `other` and stay out of the index.
   MongoDB's own `queryHash` differs across versions for the same query, so it
   is kept only as a cross-reference.
3. **Score** each shape. *Wasted reads* = `max(keysExamined, docsExamined) -
   nReturned`, summed over executions. For an update or delete, nReturned is
   the documents it matched or deleted. A count (`count`, `countDocuments`, or
   `$group` / `$count` right after the `$match`) or `distinct` returns little
   however many documents match, so its waste is `docsExamined`: with the right
   index it reads index keys only. Shapes under `--min-waste` per execution and without
   an in-memory sort are left alone.
4. **Build an index** with MongoDB's
   [ESR guideline](https://www.mongodb.com/docs/manual/tutorial/equality-sort-range-guideline/):
   equality fields (alphabetical), then sort fields, then range fields. For
   `distinct`, its key goes last, so the index alone answers it.
5. **Check existing indexes.** If one already fits the shape, the report says
   "already indexed but still slow" instead of suggesting a duplicate. The
   index must have the query's collation (or, for a query without one, the
   collection default). A collated suggestion gets its own name, since the
   default one may be taken by the same keys without the collation.
   For an `$or`, MongoDB uses indexes only when every branch has one, else it
   scans the collection. So each branch, with the fields outside the `$or`,
   gets its own ESR index; existing ones are reused and the missing ones are
   suggested together, splitting the impact. One `$or` per query, not nested.
6. **Merge.** Identical suggestions combine, and a shorter suggestion folds
   into a longer one that serves all its queries. Rank by total wasted reads.
   On a collection that recorded at least as many writes as reads and already
   has 5 or more indexes, the suggestion notes the write cost: every index
   slows every insert, and every update of its fields.
7. **Review existing indexes** (with `--uri`): redundant ones (a prefix of
   another index, or of a recommendation) and unused ones (`$indexStats`).

## Safety rules

- Never creates, hides or drops anything. Drop commands are commented out and
  hide first (`hideIndex` is reversible).
- **Unused means unused on every member.** `$indexStats` is per node, and an
  index idle on the primary may serve secondary reads. mongo-advisor reads every
  data-bearing member (hidden ones included). If any member cannot be read,
  nothing is reported as unused.
- Usage stats reset when mongod restarts. If any member has counted for less
  than `--min-window` (default 7 days), the index is "not enough data yet".
- Never suggests dropping `_id`, unique indexes (they enforce a constraint),
  TTL indexes (TTL deletes are not counted as use), or indexes still building.
- Never suggests dropping both an index and the index that would replace it.

## doctor

`mongo-advisor doctor --uri URI` checks, without changing anything:

- the connection, server version and topology (mongos is refused);
- every data-bearing member: reachable, and where its log file is (for `--log`);
- the permissions `scan` needs (`listDatabases`, `$indexStats`);
- the profiler level of each database, with the command to turn it on.

Each failed check prints its fix. Exit 1 if a check failed.

**Replica sets in Docker or Kubernetes** often advertise member names that only
the cluster resolves. Connect to one reachable node with
`?directConnection=true`, and map each member to an address you can reach:

```sh
mongo-advisor scan --uri 'mongodb://advisor:...@localhost:27017/?directConnection=true' \
  --member mongo-0.mongo:27017=localhost:27017 \
  --member mongo-1.mongo:27017=localhost:27018 \
  --member mongo-2.mongo:27017=localhost:27019
```

An unreachable member is never skipped silently: the index review is marked
incomplete and nothing is called unused.

## Permissions

Read-only. With `--uri`, a user with these built-in roles is enough:

```js
db.getSiblingDB("admin").createUser({
  user: "advisor",
  pwd: passwordPrompt(),
  roles: ["clusterMonitor", "readAnyDatabase"]
})
```

`clusterMonitor` covers `replSetGetStatus`, `$indexStats`, reading
`system.profile` and its level, and `getCmdLineOpts` (the log path `doctor`
shows). `readAnyDatabase` covers listing databases, collections and indexes.
A user with only `read` on a database cannot read its `system.profile` or
`$indexStats`; `doctor` reports that with the fix. If the profiling level
cannot be read, `scan` says so and still reads the profile.

## Limits

- **Recorded operations only.** The log and the profiler see operations slower
  than `slowms`, after `slowOpSampleRate` sampling. Counts are of recorded
  operations, not of all traffic, and impact is a relative ranking, not a
  promised saving.
- **The workload is per node.** The profiler and the log describe one node. Run
  it on each member that serves reads, or combine their logs with several
  `--log` flags.
- **Equality order is alphabetical.** Ordering by selectivity would need data
  sampling. Check the suggested index with `explain()`.
- **`$in` is treated as equality.** With a sort and 201 or more values, MongoDB
  treats it as a range; the report notes when this applies.
- Commands longer than the log's `maxLogSizeKB` (or the profiler's 50 KB) are
  truncated by MongoDB and skipped. The report counts them.
- Queries on views and time-series collections are skipped and counted: the
  filter that runs on the underlying collection is not the logged one.
- Queries with a `hint` are listed as "not analyzed": they force their index.
- Collation defaults are global; a few locales (such as `fr_CA`) have their
  own, so a query naming such a locale may not match its existing index.

Not supported:

- nested or multiple `$or`, `$nor`, `$expr`, `$text`, `hint` and complex
  `$in` optimization (reported as "not analyzed")
- multikey/array field subtleties
- sharded clusters (mongos is rejected with an error)
- any UI, daemon or automatic index changes
- LLM features

## JSON output

`--format json` writes a stable format (`schema_version: 1`). Index keys are
ordered lists (`[{"field": "status", "direction": 1}]`), lists are never
`null`, and each recommendation and drop carries its mongosh command. Examples:
[`testdata/golden/`](testdata/golden/).

## Development

Requires Go 1.25+ and Docker.

```sh
go test ./...                                              # unit tests
docker compose -f deploy/docker-compose.yml up -d --wait   # 3-member replica set
go run ./deploy/seed                                       # load data, run the bad workload
go run ./cmd/mongo-advisor scan --uri 'mongodb://localhost:27017/?directConnection=true'
go test -tags integration -p 1 -count=1 ./...              # integration tests
docker compose -f deploy/docker-compose.yml down -v
```

`MONGO_VERSION` selects the image (default `8.0`; CI tests 6.0, 7.0 and 8.0).
The members are `localhost:27017` (primary), `localhost:27117` and
`localhost:27217`, all in one container; logs land in `deploy/logs/`.
`mongo:8.0` refuses to start on Linux kernels 6.19.0–7.0.13
([SERVER-121912](https://jira.mongodb.org/browse/SERVER-121912)), which
includes some Docker Desktop VMs: use `MONGO_VERSION=8.2` locally if you hit it.
Golden reports are refreshed with `go test ./internal/report -update`.

Releases: pushing a `vX.Y.Z` tag runs the tests and GoReleaser, which builds
static binaries for linux/darwin/windows × amd64/arm64, `.deb` and `.rpm`
packages, and creates a **draft** GitHub release with them and `checksums.txt`.
It also pushes the image `ghcr.io/anand-codes-with-ai/mongo-advisor:X.Y.Z`
(and `latest`) right away. Review the draft, then publish.
Every pull request also runs a snapshot build to keep the release config
working.

## License

Apache-2.0
