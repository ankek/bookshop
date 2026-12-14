# bookshop-api

Go backend for BookShop. See `../api-structure.md` for the HTTP contract and
`../input.md` / `../reverse-engineering.md` for the constraints this implements.

## Running locally

```sh
docker compose -f ../dev.docker-compose.yml up -d

mkdir -p ../.dev/library ../.dev/import ../.dev/data

DATABASE_URL='postgres://bookshop:bookshop@localhost:5432/bookshop?sslmode=disable' \
LIBRARY_ROOT=../.dev/library IMPORT_DIR=../.dev/import DATA_DIR=../.dev/data \
LOG_FORMAT=text go run ./cmd/bookshop
```

Then create the administrator — there are no default credentials at any point:

```sh
curl -X POST http://localhost:8080/api/v1/setup \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"choose-a-real-password","email":null}'
```

## Tests

Unit tests need nothing. Integration tests need real PostgreSQL, because the
case-sensitivity and full-text behavior they assert are database-specific:

```sh
eval "$(../scripts/test-db.sh)"
go test ./...
```

Without `TEST_DATABASE_URL` the integration tests skip rather than fail.

## Layout

| Path | Contents |
|---|---|
| `cmd/bookshop` | wiring, config, graceful shutdown |
| `internal/api/httpx` | pagination envelope, error bodies — the frozen wire primitives |
| `internal/api/dto` | wire types, with the tag-enforcement test |
| `internal/api/middleware` | the per-client-class auth stacks, in chain order |
| `internal/api/handler` | handlers |
| `internal/auth` | JWT audiences, scoped tokens, bcrypt |
| `internal/pathx` | the single confined-filesystem-access helper |
| `internal/store/postgres` | pool, migrations, repositories |
| `internal/domain` | core types shared across layers |
| `internal/format` | per-format probe/extract/cover — pending |
| `internal/scanner` | walk, group, reconcile — pending |
| `internal/jobs` | the background job service: a River-backed runner for scans, purges and audit verification, plus the periodic jobs |
| `internal/push` | the authenticated WebSocket push channel: hub, topic registry, per-recipient authorization |
| `internal/watcher` | keeps a library's index in step with its folder: fsnotify and poll backends, debouncer, mass-disappearance guard |
| `internal/audit` | the tamper-evident audit log: an append-only SHA-256 hash chain, verified on demand and purged by retention |
| `internal/clientip` | resolves the source address of an HTTP request |
| `internal/logtail` | tees slog records into a redacted, bounded live-log feed |

## Things that must not be "fixed"

- `POST /api/v1/users` returns **204**, not 201, and carries no body.
- No `omitempty` on wire types: the previous serializer emitted explicit
  `null` and `0`, and clients read those keys unconditionally.
- The pagination envelope's exact field set is frozen; use `httpx.NewPage`.
- The entrypoint must never recursively `chown` the content root.
