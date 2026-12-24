# shellcheck shell=sh
# [F1224-200] Build identity for the image: derive and validate the three values
# the Dockerfile puts into -ldflags. SOURCE this file (". ./build/build-identity.sh")
# under `set -eu`; do not execute it. POSIX sh only (the builder image is alpine/ash).
# Reads WBT_VERSION, WBT_COMMIT, WBT_BUILD_DATE, RAILWAY_GIT_COMMIT_SHA; leaves
# VERSION_VAL, COMMIT_VAL, DATE_VAL; on rejection prints one line to stderr and
# exits 1. Why each guard exists is documented above the go build RUN in
# build/Dockerfile. Regression test: internal/buildinfo/build_identity_script_test.go.
VERSION_VAL="${WBT_VERSION}"
COMMIT_VAL="${WBT_COMMIT}"
DATE_VAL="${WBT_BUILD_DATE}"
if [ "${COMMIT_VAL}" = "none" ] && [ -n "${RAILWAY_GIT_COMMIT_SHA}" ]; then
    case "${RAILWAY_GIT_COMMIT_SHA}" in
        *[!0-9a-fA-F]*) echo "refusing: RAILWAY_GIT_COMMIT_SHA is not a hex sha" >&2; exit 1 ;;
    esac
    COMMIT_VAL="${RAILWAY_GIT_COMMIT_SHA}"
    if [ "${DATE_VAL}" = "unknown" ]; then
        DATE_VAL="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    fi
fi
if [ -z "${VERSION_VAL}" ]; then echo "refusing: WBT_VERSION is empty" >&2; exit 1; fi
case "${VERSION_VAL}" in
    *[!A-Za-z0-9._+-]*) echo "refusing: WBT_VERSION has characters outside [A-Za-z0-9._+-]" >&2; exit 1 ;;
esac
if [ -z "${COMMIT_VAL}" ]; then echo "refusing: WBT_COMMIT is empty" >&2; exit 1; fi
if [ "${COMMIT_VAL}" != "none" ]; then
    case "${COMMIT_VAL}" in
        *[!0-9a-fA-F]*) echo "refusing: WBT_COMMIT is neither none nor a hex sha" >&2; exit 1 ;;
    esac
fi
if [ -z "${DATE_VAL}" ]; then echo "refusing: WBT_BUILD_DATE is empty" >&2; exit 1; fi
if [ "${DATE_VAL}" != "unknown" ]; then
    case "${DATE_VAL}" in
        *[!0-9TZ:.-]*) echo "refusing: WBT_BUILD_DATE is neither unknown nor a timestamp" >&2; exit 1 ;;
    esac
fi
