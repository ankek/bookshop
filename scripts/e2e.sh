#!/bin/sh
# Build the real thing, then drive it in a browser.
#
# The end-to-end suite is not run against `ng serve` and a mocked API. It
# builds the client, embeds it in the Go binary exactly as the Docker image
# does, and points a browser at that binary talking to a real PostgreSQL and a
# real folder of real EPUB, PDF, and CBZ files. What CI runs is what an
# operator deploys.
#
# Usage:  scripts/e2e.sh [playwright args...]
#         scripts/e2e.sh --headed --debug
set -e

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
BIN=$ROOT/.dev/bookshop

# The fixture library, the server's data directory, and the saved session. Wiped
# here, once, rather than from the Playwright config: every worker process
# re-evaluates that config, and a wipe there would delete the session saved by
# the first-run project before the project depending on it could read it.
rm -rf "$ROOT/bookshop-ui/e2e/.tmp"

# --- database ---------------------------------------------------------------
# The suite starts from an installation that has never been set up, so it needs
# an empty database rather than a clean one. A container recreated from scratch
# is empty by construction; CI passes E2E_DATABASE_URL for its own service
# container, which is fresh for the same reason.
if [ -z "$E2E_DATABASE_URL" ]; then
    NAME=bookshop-e2e-pg
    PORT=${E2E_DB_PORT:-55434}

    docker rm -f "$NAME" >/dev/null 2>&1 || true
    docker run -d --name "$NAME" \
        -e POSTGRES_PASSWORD=bookshop \
        -e POSTGRES_USER=bookshop \
        -e POSTGRES_DB=bookshop_e2e \
        -p "$PORT":5432 \
        postgres:17-alpine >/dev/null

    i=0
    while [ "$i" -lt 60 ]; do
        if docker exec "$NAME" pg_isready -U bookshop -q 2>/dev/null; then break; fi
        i=$((i + 1))
        sleep 1
    done

    E2E_DATABASE_URL="postgres://bookshop:bookshop@localhost:$PORT/bookshop_e2e?sslmode=disable"
fi
export E2E_DATABASE_URL

# --- client, embedded, binary ------------------------------------------------
echo "building the client…"
(cd "$ROOT/bookshop-ui" && npm run build --silent)

# The directory is tracked (empty but for .gitkeep) so `go build` works without
# the client stage; replace its contents rather than the directory itself.
DIST=$ROOT/bookshop-api/internal/web/dist
find "$DIST" -mindepth 1 ! -name .gitkeep -exec rm -rf {} +
cp -r "$ROOT/bookshop-ui/dist/bookshop-ui/browser/." "$DIST/"

echo "building the binary…"
mkdir -p "$ROOT/.dev"
(cd "$ROOT/bookshop-api" && CGO_ENABLED=0 go build -o "$BIN" ./cmd/bookshop)

# --- run ---------------------------------------------------------------------
export E2E_BINARY=$BIN
cd "$ROOT/bookshop-ui"
exec npx playwright test "$@"
