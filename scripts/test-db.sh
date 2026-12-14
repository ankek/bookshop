#!/bin/sh
# Start a throwaway PostgreSQL for integration tests.
#
# Integration tests run against real PostgreSQL, not an in-memory substitute:
# the case-sensitivity and full-text behavior they assert are database-specific
# (input.md §4, TESTING).
#
# Usage:  eval "$(scripts/test-db.sh)"  &&  go test ./...
set -e

NAME=bookshop-test-pg
PORT=${TEST_DB_PORT:-55433}

if ! docker inspect "$NAME" >/dev/null 2>&1; then
    docker run -d --name "$NAME" \
        -e POSTGRES_PASSWORD=bookshop \
        -e POSTGRES_USER=bookshop \
        -e POSTGRES_DB=bookshop_test \
        -p "$PORT":5432 \
        postgres:17-alpine >/dev/null
elif [ "$(docker inspect -f '{{.State.Running}}' "$NAME")" != "true" ]; then
    docker start "$NAME" >/dev/null
fi

i=0
while [ "$i" -lt 60 ]; do
    if docker exec "$NAME" pg_isready -U bookshop -q 2>/dev/null; then break; fi
    i=$((i + 1))
    sleep 1
done

echo "export TEST_DATABASE_URL=postgres://bookshop:bookshop@localhost:$PORT/bookshop_test?sslmode=disable"
