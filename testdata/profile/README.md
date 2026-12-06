# system.profile fixtures

Real `system.profile` documents, one per line (mongosh `EJSON.stringify`),
one file per MongoDB version. Same capture setup as `../logv2`, keeping the
first document per scenario plus every `G_getmore` entry. Extra cases:

- `T_truncated`: `$in` with 12000 values, so the profiler replaces the command
  with `{$truncated: ..., comment: ...}` (over 50KB)
- `F_failed`: an invalid operator, so the entry has `errCode`
- one `insert`

Added for v0.2: the same `V_`, `S_`, `L_`, `R_`, `I_` and `K_` scenarios as
`../logv2/README.md`, first document per scenario.

Write fixtures: the same `W_` scenarios as `../logv2/README.md`, all documents
(`op` `update`, `remove`, `insert`, `command`, and on 8.2 `bulkWrite`). The
profiler has no batch-command entry.
