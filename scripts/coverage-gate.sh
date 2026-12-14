#!/bin/sh
# Coverage gate (FR-A-02, arch 9.2, A15).
#
#   1. Every Go package CHANGED vs the merge-base with origin/main must have
#      statement coverage >= COVERAGE_MIN_PKG (default 70).
#   2. Total statement coverage must be >= the committed baseline
#      (bookshop-api/.coverage-baseline, one number, e.g. "67.0").
#
# Works from the repo root and from bookshop-api/ (paths default relative to
# this script's location, not the caller's cwd):
#     sh scripts/coverage-gate.sh          # from repo root
#     sh ../scripts/coverage-gate.sh       # from bookshop-api/
#
# "Changed package": the directory of any added/copied/modified/renamed .go
# file (test files included, testdata/ excluded) under bookshop-api/ that
# differs between `git merge-base HEAD $COVERAGE_BASE_REF` and the working
# tree. Changed packages with no statements in the profile are skipped.
#
# Coverage is computed from the coverprofile itself, statement-weighted per
# package directory. Duplicate blocks (-coverpkg=./... emits a block once per
# test binary) are deduplicated by block key, keeping the max count. The total
# is rounded to one decimal (as `go tool cover -func` prints it) before it is
# compared with the baseline.
#
# Env overrides (mainly for tests):
#   COVERAGE_FILE          coverprofile            (default bookshop-api/coverage.out)
#   BASELINE_FILE          baseline number file    (default bookshop-api/.coverage-baseline)
#   COVERAGE_MIN_PKG       per-package minimum     (default 70)
#   COVERAGE_BASE_REF      git base ref            (default origin/main)
#   COVERAGE_MODULE        Go module path          (default github.com/bookshop-app/bookshop)
#   COVERAGE_CHANGED_PKGS  whitespace-separated changed packages (import paths
#                          or dirs relative to bookshop-api, "." = module root);
#                          when set (even empty) git is not consulted.
#
# Last stdout line: "RESULT: pass" or "RESULT: fail: <reason>". Exit code is authoritative.
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(dirname -- "$SCRIPT_DIR")
API_DIR="$REPO_ROOT/bookshop-api"

COVERAGE_FILE=${COVERAGE_FILE:-$API_DIR/coverage.out}
BASELINE_FILE=${BASELINE_FILE:-$API_DIR/.coverage-baseline}
MIN_PKG=${COVERAGE_MIN_PKG:-70}
BASE_REF=${COVERAGE_BASE_REF:-origin/main}
MODULE=${COVERAGE_MODULE:-github.com/bookshop-app/bookshop}

fail() {
    echo "RESULT: fail: $1"
    exit 1
}

[ -f "$COVERAGE_FILE" ] || fail "coverage profile not found: $COVERAGE_FILE"
[ -f "$BASELINE_FILE" ] || fail "baseline file not found: $BASELINE_FILE"
BASELINE=$(tr -d ' \t\r\n' <"$BASELINE_FILE")
case "$BASELINE" in
'' | *[!0-9.]* | *.*.*) fail "baseline is not a number: '$BASELINE'" ;;
esac

# --- changed packages -------------------------------------------------------
if [ "${COVERAGE_CHANGED_PKGS+set}" = set ]; then
    RAW=$COVERAGE_CHANGED_PKGS
else
    BASE=$(git -C "$REPO_ROOT" merge-base HEAD "$BASE_REF" 2>/dev/null) ||
        fail "cannot find merge-base with $BASE_REF (fetch it first)"
    RAW=$(git -C "$REPO_ROOT" diff --name-only --diff-filter=ACMR "$BASE" -- bookshop-api |
        awk '/\.go$/ && !/\/testdata\// { sub(/^bookshop-api\//, ""); sub(/\/?[^\/]*$/, ""); print ($0 == "" ? "." : $0) }' |
        sort -u) || fail "git diff failed"
fi

CHANGED=""
for t in $RAW; do
    t=${t#./}
    t=${t%/}
    case "$t" in
    '' | .) p=$MODULE ;;
    "$MODULE" | "$MODULE"/*) p=$t ;;
    *) p=$MODULE/$t ;;
    esac
    CHANGED="$CHANGED $p"
done

# --- compute and judge ------------------------------------------------------
OUT=$(awk -v changed="$CHANGED" -v min="$MIN_PKG" -v base="$BASELINE" '
BEGIN { n = split(changed, c, " "); for (i = 1; i <= n; i++) want[c[i]] = 1 }
/^mode:/ { next }
NF >= 3 {
    k = $1
    st[k] = $2 + 0
    if (!(k in cnt) || $3 + 0 > cnt[k]) cnt[k] = $3 + 0
}
END {
    for (k in st) {
        f = k; sub(/:.*/, "", f)
        pkg = f; sub(/\/[^\/]*$/, "", pkg)
        ps[pkg] += st[k]; ts += st[k]
        if (cnt[k] > 0) { pc[pkg] += st[k]; tc += st[k] }
    }
    if (ts == 0) { print "FAIL no statements in coverage profile"; exit }
    bad = 0
    for (p in want) {
        if (!(p in ps) || ps[p] == 0) { print "SKIP " p " (no statements)"; continue }
        pct = 100 * pc[p] / ps[p]
        if (pct < min) { printf "FAIL package %s coverage %.1f%% < %s%%\n", p, pct, min; bad = 1 }
        else printf "OK   package %s coverage %.1f%% >= %s%%\n", p, pct, min
    }
    tot = int(1000 * tc / ts + 0.5) / 10
    if (tot + 0 < base + 0) printf "FAIL total coverage %.1f%% < baseline %s%%\n", tot, base
    else printf "OK   total coverage %.1f%% >= baseline %s%%\n", tot, base
}' "$COVERAGE_FILE")

printf '%s\n' "$OUT" | sort
REASONS=$(printf '%s\n' "$OUT" | sed -n 's/^FAIL //p' | sort | paste -sd';' -)
[ -z "$REASONS" ] || fail "$REASONS"
echo "RESULT: pass"
