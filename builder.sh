#!/usr/bin/env bash
# Build the BookShop Docker image locally.
#
# Mirrors the release build (.github/workflows/release.yml): same Dockerfile,
# same VERSION build-arg, but defaults to the host platform and loads the
# result into the local Docker image store instead of pushing.
#
# Usage: ./builder.sh [options]
#   -t, --tag TAG          image tag (default: bookshop:local); repeatable
#   -v, --version VER      VERSION build-arg baked into the binary
#                          (default: git describe, else dev-<sha>)
#   -p, --platform LIST    target platform(s), e.g. linux/arm64 or
#                          linux/amd64,linux/arm64 (default: host platform)
#       --no-cache         build without the layer cache
#       --pull             always pull newer base images
#   -h, --help             show this help
#
# Building a non-native platform needs qemu binfmt handlers; building several
# platforms at once also needs a docker-container builder and the containerd
# image store to --load (see README.md "Building multi-arch images locally").
set -euo pipefail

usage() { sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'; }
die() { echo "builder.sh: $*" >&2; exit 1; }

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT"

TAGS=()
VERSION=""
PLATFORM=""
EXTRA=()

while [[ $# -gt 0 ]]; do
    case "$1" in
        -t|--tag)      [[ $# -ge 2 ]] || die "$1 needs a value"; TAGS+=("$2"); shift 2 ;;
        -v|--version)  [[ $# -ge 2 ]] || die "$1 needs a value"; VERSION="$2"; shift 2 ;;
        -p|--platform) [[ $# -ge 2 ]] || die "$1 needs a value"; PLATFORM="$2"; shift 2 ;;
        --no-cache)    EXTRA+=(--no-cache); shift ;;
        --pull)        EXTRA+=(--pull); shift ;;
        -h|--help)     usage; exit 0 ;;
        *)             usage >&2; die "unknown option: $1" ;;
    esac
done

command -v docker >/dev/null || die "docker not found in PATH"
docker buildx version >/dev/null 2>&1 || die "docker buildx plugin is required"
[[ -f Dockerfile ]] || die "Dockerfile not found in $ROOT"

[[ ${#TAGS[@]} -gt 0 ]] || TAGS=("bookshop:local")

if [[ -z "$VERSION" ]]; then
    if VERSION="$(git describe --tags --match 'v*' --dirty 2>/dev/null)"; then
        VERSION="${VERSION#v}"
    else
        sha="$(git rev-parse --short=7 HEAD 2>/dev/null || echo unknown)"
        dirty=""
        git diff --quiet HEAD 2>/dev/null || dirty="-dirty"
        VERSION="dev-${sha}${dirty}"
    fi
fi

args=(buildx build --load --build-arg "VERSION=${VERSION}")
[[ -n "$PLATFORM" ]] && args+=(--platform "$PLATFORM")
for t in "${TAGS[@]}"; do args+=(-t "$t"); done
args+=("${EXTRA[@]}" .)

echo "==> Building ${TAGS[*]} (version ${VERSION}, platform ${PLATFORM:-host})"
start=$SECONDS
docker "${args[@]}"

echo "==> Done in $((SECONDS - start))s"
docker image ls --format '    {{.Repository}}:{{.Tag}}  {{.ID}}  {{.Size}}' "${TAGS[0]}"
echo "    Run with: docker run --rm -p 8080:8080 -e DATABASE_URL=... ${TAGS[0]}"
docker tag bookshop:local ghcr.io/ankek/bookshop:latest