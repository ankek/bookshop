#!/bin/sh
set -e

USER_ID="${USER_ID:-1000}"
GROUP_ID="${GROUP_ID:-1000}"

if ! getent group "$GROUP_ID" >/dev/null 2>&1; then
    addgroup -g "$GROUP_ID" -S bookshop
fi
if ! getent passwd "$USER_ID" >/dev/null 2>&1; then
    adduser -u "$USER_ID" -G "$(getent group "$GROUP_ID" | cut -d: -f1)" -S -D bookshop
fi

# Data and import are ours to own.
mkdir -p "${DATA_DIR:-/app/data}" "${IMPORT_DIR:-/import}"
chown "$USER_ID:$GROUP_ID" "${DATA_DIR:-/app/data}" "${IMPORT_DIR:-/import}" 2>/dev/null || true

# REQUIRED (input.md §4, DIRECTORY CONTRACT): do NOT recursively chown the
# content root. It may hold hundreds of thousands of files and doing so would
# add minutes to every start. Adjust the mount point only, and warn rather than
# fail when it is not writable — a read-only library is a legitimate setup.
LIBRARY_ROOT="${LIBRARY_ROOT:-/library}"
mkdir -p "$LIBRARY_ROOT"
chown "$USER_ID:$GROUP_ID" "$LIBRARY_ROOT" 2>/dev/null || true
if ! su-exec "$USER_ID:$GROUP_ID" test -w "$LIBRARY_ROOT"; then
    echo "warning: $LIBRARY_ROOT is not writable by $USER_ID:$GROUP_ID." >&2
    echo "         Scanning and reading will work; uploads and file organization will not." >&2
fi

exec su-exec "$USER_ID:$GROUP_ID" "$@"
