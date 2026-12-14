#!/bin/sh
# Require the CI checks on the main branch (FR-E-01, arch 9.3, assumption A10).
#
# Branch protection is repository configuration, not a file, so this script is
# the deliverable. Applying it is a MAINTAINER action: CI and agents only ever
# run --dry-run.
#
# Usage:
#   scripts/require-checks.sh [--dry-run]   print the gh command and payload (default)
#   scripts/require-checks.sh --apply       PUT the protection (needs gh + admin rights)
#   scripts/require-checks.sh --verify      GET and confirm all required checks
#   scripts/require-checks.sh -h|--help
#
# Environment:
#   REPO=owner/name   target repository (default: gh repo view --json nameWithOwner)
#   BRANCH=main       protected branch
#   ALLOW_REPLACE=1   --apply: proceed even if main already requires PR reviews
#
# WARNING: PUT branches/{branch}/protection REPLACES the whole protection
# object. Settings not in the payload below (reviews, restrictions, ...) are
# reset. --apply therefore reads the current protection first and refuses to
# continue when it would drop required pull request reviews, unless
# ALLOW_REPLACE=1 is set.
set -eu

BRANCH=${BRANCH:-main}
CHECKS="build web migrations e2e"

usage() {
    sed -n '2,/^set -eu/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
}

result_fail() {
    echo "RESULT: fail: $1"
    exit 1
}

# JSON array of the required contexts, e.g. ["build","web"].
contexts_json() {
    out=""
    for c in $CHECKS; do
        out="$out${out:+,}\"$c\""
    done
    echo "[$out]"
}

# Full protection payload. strict=true keeps branches up to date before merge.
# Admins stay exempt (enforce_admins=false), no push restrictions, and no
# review rule is imposed here (null); see the warning in the header.
payload() {
    cat <<JSON
{
  "required_status_checks": {
    "strict": true,
    "contexts": $(contexts_json)
  },
  "enforce_admins": false,
  "required_pull_request_reviews": null,
  "restrictions": null
}
JSON
}

resolve_repo() {
    if [ -n "${REPO:-}" ]; then
        return 0
    fi
    command -v gh >/dev/null 2>&1 || result_fail "gh not found and REPO not set"
    REPO=$(gh repo view --json nameWithOwner --jq .nameWithOwner 2>/dev/null) ||
        result_fail "cannot determine repository (set REPO=owner/name)"
    [ -n "$REPO" ] || result_fail "cannot determine repository (set REPO=owner/name)"
}

need_gh() {
    command -v gh >/dev/null 2>&1 || result_fail "gh not found"
}

mode=${1:---dry-run}
[ $# -le 1 ] || { usage >&2; result_fail "too many arguments"; }

case "$mode" in
-h | --help)
    usage
    echo "RESULT: pass"
    exit 0
    ;;
--dry-run)
    # Contacts nothing: no gh, no network.
    repo=${REPO:-<owner>/<name>}
    echo "DRY RUN: nothing is sent to GitHub."
    echo "WARNING: PUT replaces the entire protection object of '$BRANCH'."
    echo "Command:"
    echo "  gh api --method PUT repos/$repo/branches/$BRANCH/protection --input -"
    echo "Payload:"
    payload
    echo "RESULT: pass"
    ;;
--apply)
    need_gh
    resolve_repo
    echo "WARNING: PUT replaces the entire protection object of '$BRANCH' on $REPO."
    existing=$(gh api "repos/$REPO/branches/$BRANCH/protection" \
        --jq '.required_pull_request_reviews.required_approving_review_count // empty' 2>/dev/null || true)
    if [ -n "$existing" ] && [ "${ALLOW_REPLACE:-0}" != "1" ]; then
        result_fail "existing protection requires PR reviews; applying would drop them (ALLOW_REPLACE=1 to override)"
    fi
    payload | gh api --method PUT "repos/$REPO/branches/$BRANCH/protection" --input - >/dev/null ||
        result_fail "gh api PUT failed (admin rights?)"
    echo "Applied required checks: $CHECKS"
    echo "RESULT: pass"
    ;;
--verify)
    need_gh
    resolve_repo
    have=$(gh api "repos/$REPO/branches/$BRANCH/protection" \
        --jq '[.required_status_checks.contexts[]?, .required_status_checks.checks[]?.context] | unique | .[]') ||
        result_fail "cannot read protection of $BRANCH on $REPO (unprotected or no access)"
    missing=""
    for c in $CHECKS; do
        if ! printf '%s\n' "$have" | grep -qx "$c"; then
            missing="$missing${missing:+ }$c"
        fi
    done
    if [ -n "$missing" ]; then
        echo "Missing required checks: $missing"
        result_fail "required checks missing: $missing"
    fi
    echo "All required checks present: $CHECKS"
    echo "RESULT: pass"
    ;;
*)
    usage >&2
    result_fail "unknown mode: $mode"
    ;;
esac
