#!/usr/bin/env bash
# Create a 3-node kind cluster, build and load the images, and install the
# Helm chart. Re-running rebuilds the images and rolls the pods.
#   ./scripts/kind-up.sh
#   HELM_ARGS="--set fleetSim.devices=1000" ./scripts/kind-up.sh
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$PWD/.tools:$PATH"

CLUSTER=${CLUSTER:-ota-rollout}
NS=${NAMESPACE:-ota}
TAG=${TAG:-dev-$(date +%Y%m%d%H%M%S)}

for tool in docker kind kubectl helm; do
  command -v "$tool" >/dev/null || { echo "missing $tool (see README: Kubernetes on kind)"; exit 1; }
done

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  kind create cluster --name "$CLUSTER" --config deploy/kind/cluster.yaml --wait 120s
fi
kubectl config use-context "kind-$CLUSTER" >/dev/null

for c in controller fleet-sim dashboard; do
  docker build -q -t "ota-rollout/$c:$TAG" "./$c" >/dev/null
  kind load docker-image "ota-rollout/$c:$TAG" --name "$CLUSTER"
done

# shellcheck disable=SC2086
helm upgrade --install ota deploy/helm/ota-rollout \
  --namespace "$NS" --create-namespace \
  --set image.tag="$TAG" --wait --timeout 5m ${HELM_ARGS:-}

kubectl -n "$NS" get pods -o wide
echo
echo "Dashboard: http://localhost:8086"
echo "Leader:    $(kubectl -n "$NS" get lease ota-controller -o jsonpath='{.spec.holderIdentity}' 2>/dev/null || echo '(electing)')"
