#!/usr/bin/env sh
# Runs the Go toolchain in Docker for machines without Go installed.
#   ./scripts/go.sh controller test -race ./...
#   ./scripts/go.sh fleet-sim run . -devices 500
# The first argument is the module directory. Module and build caches live in
# named volumes so repeat runs are fast. GO_DOCKER_ARGS adds docker flags,
# e.g. GO_DOCKER_ARGS="-e TEST_DATABASE_URL=postgres://ota:ota@host.docker.internal:5436/ota_test"
set -e
here="$(cd "$(dirname "$0")/.." && pwd)"
mod="$1"; shift
export MSYS_NO_PATHCONV=1
src="$here"
command -v cygpath >/dev/null 2>&1 && src="$(cygpath -w "$here")"
exec docker run --rm ${GO_DOCKER_ARGS:-} \
  -v "$src:/src" -v ota-gomod:/go/pkg/mod -v ota-gocache:/root/.cache/go-build \
  -w "/src/$mod" golang:1.24 go "$@"
