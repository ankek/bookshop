# BookShop — three-stage build (input.md §4, PACKAGING).
#
# Stage 1 builds the web client, stage 2 builds the binary with the client
# embedded, stage 3 assembles a runtime image carrying the binary plus the
# external format binaries.
#
# The runtime base is alpine, NOT scratch or distroless. This is deliberate and
# stated up front rather than discovered at build time: the format layer
# subprocesses ffmpeg/ffprobe and pdftoppm rather than binding native
# libraries into the process, for licence hygiene and to isolate crashes on
# malformed files (reverse-engineering.md §13.2).
#
# Multi-arch (linux/amd64, linux/arm64): the web and build stages are pinned to
# the BUILD platform and the Go binary is cross-compiled via GOOS/GOARCH, so no
# emulation is needed for them. Only the runtime stage runs under the target
# platform (its apk install is the one step that may need qemu).

# --- Stage 1: web client ----------------------------------------------------
# The Angular client, built ahead of the binary so stage 2 can embed it and the
# deployment stays one image (input.md §4, PACKAGING).
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /build

# The lockfile alone first: a source-only change reuses the install layer.
COPY bookshop-ui/package.json bookshop-ui/package-lock.json ./
RUN npm ci --no-audit --no-fund

COPY bookshop-ui/ ./
RUN npm run build && mv dist/bookshop-ui/browser dist-out

# --- Stage 2: binary --------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src

# Dependencies first so a source-only change reuses the module cache.
COPY bookshop-api/go.mod bookshop-api/go.sum ./
RUN go mod download

COPY bookshop-api/ ./
COPY --from=web /build/dist-out ./internal/web/dist

ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
# CGO_ENABLED=0 by default: no C dependencies unless profiling later proves a
# native imaging library necessary, which is a separately justified decision
# (input.md §4, LANGUAGE AND RUNTIME).
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
        -trimpath \
        -ldflags="-s -w -X main.version=${VERSION}" \
        -o /out/bookshop ./cmd/bookshop

# --- Stage 3: runtime -------------------------------------------------------
FROM alpine:3.21

RUN apk add --no-cache \
        ca-certificates \
        tzdata \
        su-exec \
        ffmpeg \
        poppler-utils

COPY --from=build /out/bookshop /app/bookshop
COPY entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh

# The directory contract (C1, C2). /library is a mount ROOT containing many
# libraries, not a single library.
RUN mkdir -p /library /import /app/data
VOLUME ["/library", "/import", "/app/data"]

ENV LIBRARY_ROOT=/library \
    IMPORT_DIR=/import \
    DATA_DIR=/app/data \
    SERVER_ADDR=:8080

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/api/v1/healthcheck || exit 1

ENTRYPOINT ["/entrypoint.sh"]
CMD ["/app/bookshop"]
