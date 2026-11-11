#!/usr/bin/env bash
# End-to-end smoke test against a running stack (Compose or kind):
#   1. a good build rolls out to completion,
#   2. a bad build (12% error rate) halts and rolls back,
#   3. with KIND=1, deleting the leader pod hands the Lease to the other replica.
#   BASE_URL=http://localhost:8085 ./scripts/smoke-test.sh          # Compose
#   BASE_URL=http://localhost:8086 KIND=1 ./scripts/smoke-test.sh   # kind
set -euo pipefail
BASE_URL=${BASE_URL:-http://localhost:8085}
NS=${NAMESPACE:-ota}
GOOD=${GOOD_VERSION:-9.0.$(date +%s)}

field() { grep -o "\"$1\":[^,}]*" | head -1 | cut -d: -f2- | tr -d '"'; }

wait_for() { # url, predicate description, timeout seconds, command...
  local deadline=$((SECONDS + $1)); shift
  until "$@"; do
    ((SECONDS < deadline)) || { echo "timed out"; return 1; }
    sleep 3
  done
}

echo "waiting for devices to check in..."
fleet_online() { [ "$(curl -fsS "$BASE_URL/api/fleet" | field online)" -gt 100 ] 2>/dev/null; }
wait_for 180 fleet_online

no_active() { ! curl -fsS "$BASE_URL/api/rollouts" | grep -qE '"state":"(running|paused|rolling_back)"'; }
wait_for 300 no_active

rollout() { # version → prints final state
  local id state
  id=$(curl -fsS -X POST "$BASE_URL/api/rollouts" -H 'X-Actor: smoke-test' \
        -d "{\"target_version\":\"$1\",\"waves\":[10,100],\"soak_seconds\":20}" | field id)
  echo "rollout $id -> $1" >&2
  for _ in $(seq 1 100); do
    state=$(curl -fsS "$BASE_URL/api/rollouts/$id" | field state)
    case "$state" in completed|rolled_back) echo "$state"; return;; esac
    sleep 3
  done
  echo "timeout"
}

s=$(rollout "$GOOD"); echo "good build: $s"; [ "$s" = completed ]
s=$(rollout 2.2.0);   echo "bad build:  $s"; [ "$s" = rolled_back ]

if [ "${KIND:-}" = 1 ]; then
  old=$(kubectl -n "$NS" get lease ota-controller -o jsonpath='{.spec.holderIdentity}')
  echo "deleting leader $old"
  start=$SECONDS
  kubectl -n "$NS" delete pod "${old%_*}" --wait=false
  new_leader() {
    local h; h=$(kubectl -n "$NS" get lease ota-controller -o jsonpath='{.spec.holderIdentity}')
    [ -n "$h" ] && [ "$h" != "$old" ]
  }
  wait_for 60 new_leader
  echo "new leader $(kubectl -n "$NS" get lease ota-controller -o jsonpath='{.spec.holderIdentity}') after ~$((SECONDS - start))s"
fi
echo "smoke test passed"
