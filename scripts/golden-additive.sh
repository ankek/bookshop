#!/bin/sh
# Golden additivity gate (the `ADD` gate of specs/004-metadata/tasks.md).
#
# M2 changes the wire contract additively only (api-structure.md is the
# contract of record): a golden may gain keys, never lose or change one. For
# every golden under
#
#   bookshop-api/internal/api/testdata/golden/
#   bookshop-api/internal/push/testdata/golden/
#
# that exists at $GOLDEN_BASE (default HEAD) and differs in the working tree,
# both versions are parsed and compared:
#
#   - every key path present at the base must still be present;
#   - a non-object, non-array value must be unchanged (type and value);
#   - arrays are compared element-wise (objects recursively); the current
#     array may be longer, never shorter;
#   - a deleted golden fails (all of its keys are lost);
#   - a modified non-JSON golden (OPDS .xml/.txt) fails: it has no keys to
#     add, so any change is a change.
#
# New goldens (absent at the base) are additions and always pass.
#
# Read-only: uses `git diff --name-status` and `git show <base>:<path>` and
# reads working-tree files; it never writes to the tree or the index.
#
# Usage:
#   sh scripts/golden-additive.sh                 # from any directory
#   GOLDEN_BASE=$(git merge-base HEAD main) sh scripts/golden-additive.sh
#   sh scripts/golden-additive.sh --self-test     # unit cases of the comparator
#
# Exit status: 0 additive, 1 violations found, 2 usage/environment error.
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel) || {
    echo "golden-additive: not inside a git work tree" >&2
    exit 2
}
command -v python3 >/dev/null 2>&1 || {
    echo "golden-additive: python3 is required" >&2
    exit 2
}

GOLDEN_ROOT=$root GOLDEN_BASE=${GOLDEN_BASE:-HEAD} exec python3 -I -c '
import json, os, subprocess, sys

DIRS = (
    "bookshop-api/internal/api/testdata/golden/",
    "bookshop-api/internal/push/testdata/golden/",
)

def compare(base, cur, path="$"):
    """Return a list of violations: key paths lost or values changed."""
    out = []
    if isinstance(base, dict):
        if not isinstance(cur, dict):
            return [f"{path}: object became {type(cur).__name__}"]
        for k, v in base.items():
            p = f"{path}.{k}"
            if k not in cur:
                out.append(f"{p}: key removed")
            else:
                out.extend(compare(v, cur[k], p))
        return out
    if isinstance(base, list):
        if not isinstance(cur, list):
            return [f"{path}: array became {type(cur).__name__}"]
        if len(cur) < len(base):
            out.append(f"{path}: array shrank from {len(base)} to {len(cur)} elements")
        for i, v in enumerate(base[:len(cur)]):
            out.extend(compare(v, cur[i], f"{path}[{i}]"))
        return out
    # Scalars: bool is an int subclass in Python, so compare types exactly.
    if type(base) is not type(cur) or base != cur:
        return [f"{path}: value changed {json.dumps(base)} -> {json.dumps(cur)}"]
    return out

def self_test():
    cases = [
        ({"a": 1}, {"a": 1, "b": 2}, 0),               # added key
        ({"a": 1}, {"b": 1}, 1),                       # removed key
        ({"a": 1}, {"a": 2}, 1),                       # changed scalar
        ({"a": None}, {"a": None, "x": {}}, 0),
        ({"a": None}, {"a": {}}, 1),                   # null -> object is a change
        ({"a": False}, {"a": 0}, 1),                   # bool vs int
        ({"a": {"b": 1}}, {"a": {"b": 1, "c": 2}}, 0), # nested addition
        ({"a": {"b": 1}}, {"a": 1}, 1),                # object -> scalar
        ([{"id": 1}], [{"id": 1, "x": 0}], 0),         # array of objects, added key
        ([{"id": 1}], [{"x": 0}], 1),                  # array element lost key
        ([1, 2], [1, 2, 3], 0),                        # appended element
        ([1, 2], [1], 1),                              # shrank
        ([1, 2], [2, 1], 2),                           # reordered scalars
        ({"a": [1]}, {"a": "1"}, 1),                   # array -> string
    ]
    bad = 0
    for i, (b, c, want) in enumerate(cases):
        got = compare(b, c)
        if len(got) != want:
            bad += 1
            print(f"self-test case {i}: {b} vs {c}: got {got}, want {want} violation(s)")
    if bad:
        print(f"golden-additive self-test: {bad} case(s) failed")
        return 1
    print(f"golden-additive self-test: {len(cases)} cases passed")
    return 0

def git(root, *args):
    r = subprocess.run(["git", "-C", root, *args], capture_output=True)
    if r.returncode != 0:
        msg = r.stderr.decode(errors="replace")
        sys.stderr.write(f"golden-additive: git {chr(32).join(args)} failed: {msg}")
        sys.exit(2)
    return r.stdout

def main():
    if sys.argv[1:] == ["--self-test"]:
        return self_test()
    if sys.argv[1:]:
        sys.stderr.write("usage: golden-additive.sh [--self-test]\n")
        return 2
    root, base = os.environ["GOLDEN_ROOT"], os.environ["GOLDEN_BASE"]
    git(root, "rev-parse", "--verify", "--quiet", f"{base}^{{commit}}")

    # Base vs working tree (staged and unstaged). Untracked files never appear
    # here, and they are new goldens anyway. Renames are not detected, so a
    # renamed golden shows as a deletion and fails.
    raw = git(root, "diff", "--no-renames", "--name-status", "-z", base, "--", *DIRS)
    fields = [f for f in raw.decode().split("\0") if f]
    changes = list(zip(fields[0::2], fields[1::2]))

    checked, problems = 0, []
    for status, path in changes:
        if status == "A":
            continue
        if status == "D":
            problems.append(f"{path}: golden deleted (every key lost)")
            continue
        checked += 1
        base_text = git(root, "show", f"{base}:{path}")
        try:
            with open(os.path.join(root, path), "rb") as fh:
                cur_text = fh.read()
        except OSError as e:
            problems.append(f"{path}: cannot read working copy: {e}")
            continue
        if not path.endswith(".json"):
            problems.append(f"{path}: non-JSON golden modified (only JSON goldens may gain keys)")
            continue
        try:
            b, c = json.loads(base_text), json.loads(cur_text)
        except ValueError as e:
            problems.append(f"{path}: invalid JSON: {e}")
            continue
        problems.extend(f"{path}: {v}" for v in compare(b, c))

    for p in problems:
        print(p)
    if problems:
        print(f"golden-additive: FAIL, {len(problems)} violation(s) against {base}")
        return 1
    print(f"golden-additive: OK, {checked} modified golden(s) additive against {base}")
    return 0

sys.exit(main())
' "$@"
