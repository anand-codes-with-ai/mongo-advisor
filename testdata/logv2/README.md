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
