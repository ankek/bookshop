# Contributing

Bookshop is a Go API (`bookshop-api/`) with an Angular client (`bookshop-ui/`), backed by PostgreSQL. This guide covers running a development stack, running the tests safely, and the two quality gates a change must pass: the coverage gate and the golden files.

## Contents

- [Running a development stack](#running-a-development-stack)
- [Running the tests](#running-the-tests)
- [Coverage gate](#coverage-gate)
- [Golden files and the API wire rule](#golden-files-and-the-api-wire-rule)
- [Releases](#releases)

## Running a development stack

`dev.docker-compose.yml` builds the app from your checkout and runs it next to PostgreSQL:

```sh
docker compose -f dev.docker-compose.yml up -d --build
```

Then open <http://localhost:8080>. Set `BOOKSHOP_PORT` if 8080 is taken (for example `BOOKSHOP_PORT=8090`).

Library, import and data folders live under `.dev/` (git-ignored). Put books in `.dev/library/<some-library>/` and create a library over that subpath.

To run the server on the host with `go run` instead, start only the database:

```sh
docker compose -f dev.docker-compose.yml up -d postgres
cd bookshop-api && DATABASE_URL='postgres://bookshop:bookshop@localhost:5432/bookshop?sslmode=disable' \
  LIBRARY_ROOT=../.dev/library IMPORT_DIR=../.dev/import DATA_DIR=../.dev/data \
  LOG_FORMAT=text go run ./cmd/bookshop
```

## Running the tests

Integration tests run against real PostgreSQL, not a substitute.

> **Warning: the tests delete data.** Integration tests `TRUNCATE` every data table
> (see `bookshop-api/internal/store/postgres/testing.go`). Never point
> `TEST_DATABASE_URL` at your development database or any real one. Obtain it only
> from the script below.

Start (or reuse) the throwaway test database and export `TEST_DATABASE_URL`:

```sh
eval "$(scripts/test-db.sh)"
```

This runs a container named `bookshop-test-pg` on port 55433 (override with `TEST_DB_PORT`). Without `TEST_DATABASE_URL`, the database tests skip rather than fail.

Server, from `bookshop-api/`. `-p 1` is required because the packages share one database:

```sh
cd bookshop-api
go vet ./...
go test -race -p 1 ./...
```

Client, from `bookshop-ui/`:

```sh
cd bookshop-ui
npx prettier --check "src/**/*.{ts,html,scss}" "e2e/**/*.ts" playwright.config.ts
npm test -- --no-watch
npm run build
```

End to end, from the repository root. The script builds the client, embeds it in the Go binary, starts a fresh PostgreSQL container (`bookshop-e2e-pg`, port 55434) and drives a browser against it. Extra arguments go to Playwright:

```sh
scripts/e2e.sh
scripts/e2e.sh --headed --debug
```

## Coverage gate

`scripts/coverage-gate.sh` enforces two rules:

1. Every Go package changed relative to the merge-base with `origin/main` has at least 70% statement coverage.
2. Total coverage is at least the committed baseline in `bookshop-api/.coverage-baseline` (currently 67.0).

Produce the profile, then run the gate:

```sh
eval "$(scripts/test-db.sh)"
cd bookshop-api
go test -race -p 1 -coverpkg=./... -coverprofile=coverage.out ./...
cd ..
sh scripts/coverage-gate.sh
```

The last line of output is `RESULT: pass` or `RESULT: fail: <reason>`. The script's header lists its environment overrides. Its own tests are in `scripts/coverage-gate_test.sh`.

The baseline only moves up: when total coverage rises, raise `bookshop-api/.coverage-baseline` in a manual commit in the same PR. Never lower it; add tests instead.

## Golden files and the API wire rule

The `/api/v1` wire format never changes without a new version alongside the old one. Changes are additive only, with explicit JSON tags, and every new or changed response (including every push envelope) is pinned by a golden file in `bookshop-api/internal/api/testdata/golden/`.

After an intended response change, regenerate the goldens and review the diff line by line. An unexpected change there is a wire break:

```sh
cd bookshop-api
go test ./internal/api/ -run TestGolden -update
git diff internal/api/testdata/golden
```

Commit the updated golden files with the change that caused them. Do not run `-update` just to make a failing test pass.

## Releases

Releases are tagged manually by the maintainer. Contributors do not need to bump versions or tag.
