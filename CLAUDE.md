# mongo-advisor — Index advisor for self-hosted MongoDB

## What this is
An open-source (Apache-2.0), deterministic (no LLM) CLI that analyzes a self-hosted
MongoDB workload and recommends indexes to create and drop. Single static Go binary,
usable on air-gapped hosts.

## Why it exists (positioning — keep the README honest about this)
- MongoDB's Performance Advisor only exists in Atlas (M10+) and paid Ops Manager / Cloud Manager.
- Existing OSS options are experimental (mindexer), old heuristic tools (Dex),
  LLM-based and stale (andriik/mongodb-index-advisor), or log-analysis only (mdbkit).
- mtools log commands broke when MongoDB 4.4 moved to structured JSON logs (logv2).
- Gap: a maintained, deterministic, logv2-aware advisor.

## Inputs
1. `system.profile` collection (via connection URI)
2. mongod logv2 slow-query log files (offline mode, no DB connection needed)
3. `$indexStats` + `listIndexes` (via URI) for existing/unused index analysis

## Core pipeline
```
ingest (profile | logv2) -> normalize to query shapes (queryHash / planCacheKey)
  -> score shapes -> generate candidate indexes (ESR rule) -> dedupe vs existing
  -> report (markdown + mongosh createIndex/dropIndex commands)
```

### Scoring
- Per shape: wasted_reads = (docsExamined - nReturned) * execution_count
- Rank recommendations by total wasted_reads they would eliminate (same idea as
  Atlas Performance Advisor's "impact").
- Also flag: COLLSCAN, in-memory SORT (hasSortStage / blocking sort), high
  keysExamined/nReturned ratio.

### Index generation
- Follow MongoDB's ESR guideline: Equality fields, then Sort fields, then Range fields.
- Detect redundant indexes (an index that is a prefix of another).
- Detect unused indexes from `$indexStats` (respect uptime: stats reset on restart —
  report the observation window).

## MVP scope (v0.1)
- Replica set / standalone, MongoDB 6.0+ (logv2); CI tests 6.0, 7.0, 8.0
- find + simple aggregate ($match/$sort at pipeline start) shapes
- CLI only: `mongo-advisor scan --uri ...` and `mongo-advisor scan --log mongod.log`
- Output: markdown report to stdout/file, `--format json` option

## Explicit non-goals for v0.1 (state them in README)
- `$or` / complex `$in` shape optimization
- Multikey/array-field subtleties beyond a warning
- Sharded clusters
- Any UI, daemon, or auto-applying indexes (never create indexes automatically)
- LLM features

## Tech
- Latest stable Go, `CGO_ENABLED=0` static builds
- Official MongoDB Go driver (v2)
- stdlib `flag` for CLI (decided M1: one subcommand; revisit cobra at 3+ subcommands)
- stdlib `testing` only (no testify)
- goreleaser for multi-platform releases + Homebrew tap (later milestone)

## Suggested layout (propose changes if you disagree)
```
cmd/mongo-advisor/      main
internal/ingest/        profile reader, logv2 parser
internal/shape/         query shape normalization
internal/analyze/       scoring, ESR candidate generation, redundancy, unused
internal/report/        markdown + json renderers
testdata/               sample logv2 lines, golden reports
internal/workload/       seed data + deliberately bad workload (shared by seed and integration tests)
deploy/                 docker-compose for local Mongo replica set + seed workload
```
Packages are created only when their first code lands.

## Design decisions (agreed M1)
- Shape identity: own fingerprint from the command (collection, filter fields +
  operator class, sort keys). `queryHash` / `planCacheShapeHash` (8.0+ name;
  `queryHash` deprecated) kept only as a cross-reference.
- `system.profile` and `$indexStats` are per-node. Unused-index detection must
  query every replica set member (M4; compose moves to 3 nodes then). Never call
  an index unused based on one node.
- Profiler/slow log only see ops above `slowms` after sampling: execution_count
  is logged ops, not real traffic. Impact is a relative ranking; README must say so.

## Testing strategy
- Unit tests for the logv2 parser with real sample log lines (testdata/).
- Golden-file tests for reports.
- Integration: docker-compose Mongo replica set + a seed script that creates
  collections and runs a deliberately bad workload (missing indexes, in-memory
  sorts, redundant indexes). The advisor must recommend the expected fixes.
- Verify recommendations: apply suggested index on the test DB, re-run workload,
  assert docsExamined drops.

## Milestones
1. Skeleton, CI (lint + test), docker-compose replica set, seed workload
2. logv2 + system.profile ingestion -> normalized shapes
3. Scoring + ESR index generation + markdown report
4. Redundant/unused index detection, JSON output
5. README with real before/after numbers, goreleaser, v0.1.0 launch

## Working rules for Claude
- ALWAYS propose a plan and wait for my explicit approval before writing code.
- Work one milestone at a time; small, reviewable commits.
- Write tests alongside code; run them before declaring anything done.
- Branch + PR workflow: every change goes on a feature branch (`feat/...`, `fix/...`,
  `docs/...`, `ci/...`), pushed to origin, merged via a pull request I review.
  Never push to `main`, never merge a PR, never force-push a shared branch.
- If a MongoDB behavior is uncertain (log field names, profiler fields, version
  differences), verify against MongoDB docs instead of assuming, and tell me.
- Be direct; flag bad design choices, including mine.
