#!/usr/bin/env bash
# Every access is scoped to a dedicated kubeconfig, explicit context and namespace.
set -euo pipefail
LAB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STATE_DIR="$LAB_DIR/.state"
LAB_CLUSTER="${KEEPALIVE_LAB_CLUSTER:-keepalive-p0}"
LAB_NAMESPACE="${KEEPALIVE_LAB_NAMESPACE:-keepalive-lab}"
if [[ "$LAB_CLUSTER" != "keepalive-p0" ]]; then
  echo "Refusing non-lab cluster: $LAB_CLUSTER" >&2
  exit 2
fi
if [[ "$LAB_NAMESPACE" != "keepalive-lab" ]]; then
  echo "Refusing non-lab namespace: $LAB_NAMESPACE" >&2
  exit 2
fi
LAB_CONTEXT="kind-keepalive-p0"
LAB_NODE="keepalive-p0-control-plane"
KIND_BIN="$STATE_DIR/bin/kind-v0.27.0"
k() {
  kubectl --kubeconfig "$STATE_DIR/kubeconfig" --context "$LAB_CONTEXT" --namespace "$LAB_NAMESPACE" "$@"
}
guard_lab() {
  [[ -f "$STATE_DIR/kubeconfig" ]] || { echo "Run lab/setup.sh first" >&2; exit 2; }
  local actual_cluster actual_marker
  actual_cluster="$(docker inspect --format '{{ index .Config.Labels "io.x-k8s.kind.cluster" }}' "$LAB_NODE")"
  [[ "$actual_cluster" == "$LAB_CLUSTER" ]] || { echo "Refusing: Docker Kind cluster identity mismatch" >&2; exit 2; }
  actual_marker="$(k get namespace "$LAB_NAMESPACE" -o 'jsonpath={.metadata.annotations.keepalive\.ai/lab}')"
  [[ "$actual_marker" == "$LAB_CLUSTER" ]] || { echo "Refusing namespace without local lab marker" >&2; exit 2; }
}
