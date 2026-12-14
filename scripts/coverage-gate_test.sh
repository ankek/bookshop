#!/bin/sh
# Tests for coverage-gate.sh using synthetic coverprofiles and injected
# changed-package lists (no git diff, no go test). Each failing expectation has
# a positive control (pass case) next to it.
#   sh scripts/coverage-gate_test.sh
set -u

HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
GATE="$HERE/coverage-gate.sh"
T=$(mktemp -d) || exit 1
trap 'rm -rf "$T"' EXIT
M=github.com/bookshop-app/bookshop
FAILED=0

# a: 8/10 = 80%, b: 5/10 = 50%, total 13/20 = 65.0
cat >"$T/basic.out" <<EOP
mode: set
$M/internal/a/a.go:1.1,2.2 8 1
$M/internal/a/a.go:3.1,4.2 2 0
$M/internal/b/b.go:1.1,2.2 5 1
$M/internal/b/b.go:3.1,4.2 5 0
EOP
# duplicate blocks: same block with count 0 and 1 -> covered after dedupe (a = 100%);
# z has only zero-statement blocks.
cat >"$T/dup.out" <<EOP
mode: atomic
$M/internal/a/a.go:1.1,2.2 10 0
$M/internal/a/a.go:1.1,2.2 10 1
$M/internal/z/z.go:1.1,2.2 0 0
EOP
# same shape, never covered in any copy -> must fail
cat >"$T/dup-uncovered.out" <<EOP
mode: atomic
$M/internal/a/a.go:1.1,2.2 10 0
$M/internal/a/a.go:1.1,2.2 10 0
EOP
printf '60.0\n' >"$T/base60"
printf '70.0\n' >"$T/base70"
printf '67.0\n' >"$T/base67"
: >"$T/empty.out"

# run <name> <expected exit 0|1> <expected-output-substring> <env assignments...>
run() {
    name=$1 want=$2 needle=$3
    shift 3
    out=$(env "$@" sh "$GATE" 2>&1)
    rc=$?
    last=$(printf '%s\n' "$out" | tail -n 1)
    ok=1
    [ "$rc" -eq "$want" ] || ok=0
    case "$want:$last" in
    0:"RESULT: pass") ;;
    1:"RESULT: fail: "*) ;;
    *) ok=0 ;;
    esac
    case "$out" in *"$needle"*) ;; *) ok=0 ;; esac
    if [ "$ok" -eq 1 ]; then
        echo "ok   - $name"
    else
        echo "FAIL - $name (rc=$rc, wanted $want, needle '$needle')"
        printf '%s\n' "$out" | sed 's/^/       /'
        FAILED=$((FAILED + 1))
    fi
}

# positive control: changed pkg a (80%) and total 65 >= 60
run "pass: changed pkg above 70, total above baseline" 0 "package $M/internal/a coverage 80.0%" \
    COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS="internal/a"
# negative control: changed pkg b is 50%
run "fail: changed package below 70" 1 "package $M/internal/b coverage 50.0% < 70%" \
    COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS="internal/a internal/b"
# negative control: total 65.0 < 70.0 (package itself fine)
run "fail: total below baseline" 1 "total coverage 65.0% < baseline 70.0%" \
    COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/base70" COVERAGE_CHANGED_PKGS="internal/a"
# unchanged low-coverage package b is ignored (positive); changing it flips it (above)
run "pass: unchanged low-coverage package ignored" 0 "RESULT: pass" \
    COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS="$M/internal/a"
# no changed packages -> only the total is judged
run "pass: no changed packages, only total checked" 0 "total coverage 65.0%" \
    COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS=""
# dedupe: positive (max count wins -> 100%) ...
run "pass: duplicate blocks deduped by max count" 0 "package $M/internal/a coverage 100.0%" \
    COVERAGE_FILE="$T/dup.out" BASELINE_FILE="$T/base67" COVERAGE_CHANGED_PKGS="internal/a"
# ... and its negative control (never covered, still fails; also proves dedupe does not double-count)
run "fail: duplicate blocks never covered" 1 "package $M/internal/a coverage 0.0% < 70%" \
    COVERAGE_FILE="$T/dup-uncovered.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS="internal/a"
run "pass: zero-statement package skipped" 0 "SKIP $M/internal/z" \
    COVERAGE_FILE="$T/dup.out" BASELINE_FILE="$T/base67" COVERAGE_CHANGED_PKGS="internal/a internal/z"
run "pass: custom COVERAGE_MIN_PKG" 0 "RESULT: pass" \
    COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS="internal/b" COVERAGE_MIN_PKG=50
run "fail: missing coverage file" 1 "coverage profile not found" \
    COVERAGE_FILE="$T/nope.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS=""
run "fail: missing baseline file" 1 "baseline file not found" \
    COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/nope" COVERAGE_CHANGED_PKGS=""
run "fail: empty profile" 1 "no statements" \
    COVERAGE_FILE="$T/empty.out" BASELINE_FILE="$T/base60" COVERAGE_CHANGED_PKGS=""

# works from any cwd (repo root and bookshop-api/); defaults resolve via script location
for d in "$HERE/.." "$HERE/../bookshop-api"; do
    if [ -d "$d" ]; then
        out=$(cd "$d" && env COVERAGE_FILE="$T/basic.out" BASELINE_FILE="$T/base60" \
            COVERAGE_CHANGED_PKGS="internal/a" sh "$GATE" 2>&1)
        case "$out" in
        *"RESULT: pass") echo "ok   - cwd independent ($(basename "$(cd "$d" && pwd)"))" ;;
        *) echo "FAIL - cwd independent ($d)"; FAILED=$((FAILED + 1)) ;;
        esac
    fi
done

if [ "$FAILED" -eq 0 ]; then
    echo "RESULT: pass"
else
    echo "RESULT: fail: $FAILED case(s) failed"
    exit 1
fi
