# Stage 1: Build the React/Vite frontend
# [F0929-69] Base images pinned by digest (not tag alone) so a tag repoint
# upstream (accidental or malicious) can't silently change what Railway
# builds from. Digests are manifest-list (index) digests, verified fresh via
# `docker buildx imagetools inspect <image>@<digest>` at implementation time
# -- re-verify before bumping a base image version.
FROM node:22-alpine@sha256:0a7108bf6c7bf5de370ffb1a3ed6be93d405b43ff159f681a8d18c0e2bc2e402 AS frontend

WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --ignore-scripts
COPY web/ ./
# [GTD 4330b849] The frontend quality gate lives here, not only in CI, because
# Railway never runs CI: railway.toml pins builder="dockerfile" and
# dockerfilePath="build/Dockerfile", so a merge goes straight from the repo
# into this file and on into the //go:embed source at stage 2. `npm run build`
# is `tsc -b && vite build` — it catches type errors and nothing else, so
# without these two lines frontend code that eslint or vitest rejects ships.
# Fails the build closed on purpose, for the same reason as the build-identity
# guard below: a blocked deploy is loud and leaves the current version serving,
# un-linted shipped code is silent.
RUN npm run lint
RUN npm run test
RUN npm run build

# Stage 2: Build the Go binary (with embedded frontend)
FROM golang:1.26.12-alpine@sha256:e48d0fb2a2d1aa6959b08cc4424ac6ec0f166af3812b6beec13b56dfc401c674 AS builder

# Build identity for internal/buildinfo (GTD 61838147 — the MCP server's
# serverInfo.version and the wayneblacktea://system/build-info resource read
# these at runtime). Defaults are the SAME sentinels internal/buildinfo/buildinfo.go
# itself defaults to, so `docker build .` with no --build-arg produces an
# identical, obviously-unreleased binary — verified: an unmodified `docker
# build` here embeds "dev"/"none"/"unknown", never a value that could pass
# for a real version. The deploying pipeline (Railway or any CI) overrides
# these via `docker build --build-arg WBT_VERSION=... --build-arg WBT_COMMIT=...
# --build-arg WBT_BUILD_DATE=...`.
# [F1124-41] The WBT_ prefix is deliberate: Railway injects a user-defined
# service variable into any same-named ARG, so an unprefixed generic-named
# service variable would silently switch off the RAILWAY_GIT_COMMIT_SHA path
# or forge the embedded version. The old unprefixed names are no longer read
# at all.
ARG WBT_VERSION=dev
ARG WBT_COMMIT=none
ARG WBT_BUILD_DATE=unknown

# Railway wiring. Railway injects its own variables into the build ONLY for
# names the Dockerfile declares with ARG, in the stage that needs them
# (https://docs.railway.com/builds/dockerfiles: "you must specify them in the
# Dockerfile using the ARG command" … "declare your environment variables in
# the stage they are required in"). RAILWAY_GIT_COMMIT_SHA is a Railway-
# provided variable, populated when the deploy originated from the GitHub
# trigger. The empty default keeps a plain `docker build` byte-identical to
# before: with nothing injected this stays empty, the branch below is skipped,
# and the binary still embeds dev/none/unknown.
ARG RAILWAY_GIT_COMMIT_SHA=

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Copy the built frontend into the path expected by //go:embed in cmd/server/main.go
COPY --from=frontend /web/dist ./cmd/server/web/dist
# Precedence: an explicit --build-arg always wins; Railway's injected SHA is
# only consulted when WBT_COMMIT was left at its sentinel. Date is derived in the
# same branch, so it moves together with Commit and never claims a build time
# for a build whose commit is unknown. Version is deliberately NOT derived —
# only an explicit WBT_VERSION sets a real version (the Railway service
# variable, set to the new tag at every PR merge; see docs/ops.md), a commit
# SHA must not masquerade as one.
#
# The hex assertion is load-bearing, not decoration. This value is interpolated
# into the -ldflags string, and go build re-splits that string on whitespace —
# so a value containing whitespace becomes ADDITIONAL linker flags rather than
# part of the commit. A second -X for the same symbol wins, which means an
# unvalidated value can silently rewrite buildinfo.Version into something that
# looks like a real release. That is the exact failure internal/buildinfo exists
# to prevent (see its doc comment: a plausible-looking fake version is worse
# than an obviously-fake one). Verified by PoC: shell metacharacters do NOT
# execute here (ARGs reach RUN as env vars and "${VAR}" expansion does not
# re-parse them) and the payload can never become a separate `go build`
# argument, so -toolexec is unreachable — the only real primitive is the extra
# -X. The guards below close that primitive for every value that reaches the
# -ldflags string: RAILWAY_GIT_COMMIT_SHA, WBT_COMMIT (hex only or the sentinel
# "none"), WBT_VERSION (a conservative version charset, never empty) and
# WBT_BUILD_DATE (a timestamp charset or the sentinel "unknown"). Empty values
# are rejected, not treated as unset.
#
# Fails the build closed on purpose: a blocked deploy is loud, a forged build
# identity is silent, and the running service is unaffected either way —
# Railway removes the previous deployment only once a new one reaches Active,
# so a failed build leaves the current version serving.
# [F1130-02] The -X symbol paths below must carry the go.mod module path; TestLdflagsXPaths_MatchModulePath fails when they drift.
RUN set -eu; \
    VERSION_VAL="${WBT_VERSION}"; \
    COMMIT_VAL="${WBT_COMMIT}"; \
    DATE_VAL="${WBT_BUILD_DATE}"; \
    if [ "${COMMIT_VAL}" = "none" ] && [ -n "${RAILWAY_GIT_COMMIT_SHA}" ]; then \
        case "${RAILWAY_GIT_COMMIT_SHA}" in \
            *[!0-9a-fA-F]*) echo "refusing: RAILWAY_GIT_COMMIT_SHA is not a hex sha" >&2; exit 1 ;; \
        esac; \
        COMMIT_VAL="${RAILWAY_GIT_COMMIT_SHA}"; \
        if [ "${DATE_VAL}" = "unknown" ]; then \
            DATE_VAL="$(date -u +%Y-%m-%dT%H:%M:%SZ)"; \
        fi; \
    fi; \
    if [ -z "${VERSION_VAL}" ]; then echo "refusing: WBT_VERSION is empty" >&2; exit 1; fi; \
    case "${VERSION_VAL}" in \
        *[!A-Za-z0-9._+-]*) echo "refusing: WBT_VERSION has characters outside [A-Za-z0-9._+-]" >&2; exit 1 ;; \
    esac; \
    if [ -z "${COMMIT_VAL}" ]; then echo "refusing: WBT_COMMIT is empty" >&2; exit 1; fi; \
    if [ "${COMMIT_VAL}" != "none" ]; then \
        case "${COMMIT_VAL}" in \
            *[!0-9a-fA-F]*) echo "refusing: WBT_COMMIT is neither none nor a hex sha" >&2; exit 1 ;; \
        esac; \
    fi; \
    if [ -z "${DATE_VAL}" ]; then echo "refusing: WBT_BUILD_DATE is empty" >&2; exit 1; fi; \
    if [ "${DATE_VAL}" != "unknown" ]; then \
        case "${DATE_VAL}" in \
            *[!0-9TZ:.-]*) echo "refusing: WBT_BUILD_DATE is neither unknown nor a timestamp" >&2; exit 1 ;; \
        esac; \
    fi; \
    echo "build identity: version=${VERSION_VAL} commit=${COMMIT_VAL} date=${DATE_VAL}"; \
    CGO_ENABLED=0 go build -ldflags "-X github.com/Wayne997035/wayneblacktea/v2/internal/buildinfo.Version=${VERSION_VAL} \
    -X github.com/Wayne997035/wayneblacktea/v2/internal/buildinfo.Commit=${COMMIT_VAL} \
    -X github.com/Wayne997035/wayneblacktea/v2/internal/buildinfo.Date=${DATE_VAL}" \
    -o /app/server ./cmd/server/

# Stage 3: Minimal runtime image
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

# [F1211-24] The pinned base lags the package repository, so take its current
# security fixes at build time. [F1213-07] A RUN layer is cached by its text, so
# without a changing input a later build would reuse an old upgrade. The ARG
# below changes with every commit, which re-runs the upgrade. That only holds
# when Railway injects the SHA (GitHub-triggered deploys); a deploy without it
# (`railway up`) can still hit the cache and get an older upgrade.
# ARG scope is per stage, so the builder-stage ARG does not reach this stage.
# It exists only to change the cache key: the empty default keeps a plain
# `docker build` unchanged, and it is not copied into ENV.
ARG RAILWAY_GIT_COMMIT_SHA=
RUN apk --no-cache upgrade && \
    apk --no-cache add ca-certificates && \
    addgroup -S appgroup && \
    adduser -S appuser -G appgroup

WORKDIR /app
COPY --from=builder /app/server .

USER appuser
EXPOSE 8420

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://localhost:8420/health || exit 1

ENTRYPOINT ["/app/server"]
