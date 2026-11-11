#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$PWD/.tools:$PATH"
kind delete cluster --name "${CLUSTER:-ota-rollout}"
