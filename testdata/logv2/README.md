# logv2 fixtures

Real mongod log lines, unedited, one file per MongoDB version. Captured from
`deploy/docker-compose.yml` (`--slowms=0`) after `go run ./deploy/seed`, plus a
few extra mongosh queries:

- `T_truncated`: `$in` with 5000 values, so the command exceeds `maxLogSizeKB`
- `G_getmore`: batchSize 100, limit 300 (one find + two getMore lines)
- `X_ejson`: an ObjectId value, to check extended JSON is decoded as values
- `U_or`: an `$or` filter (unsupported shape)

Each file also holds the first log line (not a slow query), one `insert`, and
`admin` namespace lines, some with `"command":"unrecognized"` (a string).

8.0 is missing: `mongo:8.0` refuses to start on the dev machine's Docker kernel
(SERVER-121912). 8.2 has the same 8.0+ fields (`planCacheShapeHash`,
`workingMillis`, `queryShapeHash`).

Added for v0.2 (database `m6`, same capture on 6.0, 7.0 and 8.2, first line per
scenario):

- `V_view`, `S_timeseries`: queries on a view and a time-series collection
  (both carry `resolvedViews`; 8.0+ also `collectionType`), skipped
- `L_collection_collation`: a collection with a default collation, no query
  collation; `L_query_collation`: a query with `{locale: "en", strength: 2}`
- `R_regex_prefix` (`/^n1/`), `R_regex_ci` (`$regex` with `$options: "i"`)
- `I_hint`: `hint({_id: 1})`
- `K_count`: `countDocuments` (an aggregate with `$match` then `$group`)

Write fixtures (database `m7`, all lines with a `W_` comment): `W_update`
(updateMany), `W_upsert`, `W_update_hint` (hint and collation), `W_delete`,
`W_fam_update` / `W_fam_remove` (findAndModify), `W_count` (count command),
`W_distinct`, `W_insert`, and on 8.2 `W_bulkwrite` (an update and a delete
statement). Updates and deletes appear twice: once per statement on `m7.ev`
(`"type":"update"` / `"remove"`, 8.2 bulkWrite `"type":"msg"`) and once as the
batch command on `m7.$cmd`. 6.0 and 7.0 log no `nreturned` for findAndModify,
and 7.0 no `queryHash` for writes.
