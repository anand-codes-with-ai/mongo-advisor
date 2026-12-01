# mongo-advisor

Deterministic index advisor for self-hosted MongoDB. It reads `system.profile`
or mongod logv2 slow-query logs and recommends indexes to create and drop.
No LLM, single static binary.

**Status: under development, not usable yet.** See [CLAUDE.md](CLAUDE.md) for
the design and milestones.

## Development

Requires Go 1.25+ and Docker.

```sh
go test ./...                                         # unit tests

docker compose -f deploy/docker-compose.yml up -d --wait   # 3-member replica set
go run ./deploy/seed                                  # load data, run bad workload
go test -tags integration -p 1 -count=1 ./...
docker compose -f deploy/docker-compose.yml down -v
```

Try it (prints a markdown report):

```sh
go run ./cmd/mongo-advisor scan --log deploy/logs/mongod.log
go run ./cmd/mongo-advisor scan --log deploy/logs/mongod.log --format json   # machine-readable, schema_version 1
go run ./cmd/mongo-advisor scan --uri 'mongodb://localhost:27017/?directConnection=true'
# log analysis, with real index metadata from a connection:
go run ./cmd/mongo-advisor scan --log deploy/logs/mongod.log --uri 'mongodb://localhost:27017/?directConnection=true'
```

`MONGO_VERSION` selects the image (default `8.0`; CI tests 6.0, 7.0, 8.0).
Members: `localhost:27017` (primary), `localhost:27117`, `localhost:27217`, all
in one container. Logs land in `deploy/logs/` (`mongod.log` is the primary).

Note: `mongo:8.0` refuses to start on Linux kernels 6.19.0–7.0.13
([SERVER-121912](https://jira.mongodb.org/browse/SERVER-121912)), which
includes some Docker Desktop VMs. Use `MONGO_VERSION=8.2` locally if you hit it.

## License

Apache-2.0
