#!/usr/bin/env bash
# Creates only the named local Kind cluster. Does not touch the user's kubeconfig.
set -euo pipefail
source "$(dirname "$0")/common.sh"
umask 077
mkdir -p "$STATE_DIR/bin" "$STATE_DIR/evidence"
for dependency in docker kubectl curl python3; do
  command -v "$dependency" >/dev/null || { echo "Missing required command: $dependency" >&2; exit 1; }
done
docker info >/dev/null
if [[ ! -x "$KIND_BIN" ]]; then
  case "$(uname -s)/$(uname -m)" in
    Darwin/arm64) platform=darwin-arm64 ;;
    Darwin/x86_64) platform=darwin-amd64 ;;
    Linux/aarch64|Linux/arm64) platform=linux-arm64 ;;
    Linux/x86_64) platform=linux-amd64 ;;
    *) echo "Unsupported Kind platform" >&2; exit 1 ;;
  esac
  kind_url="https://github.com/kubernetes-sigs/kind/releases/download/v0.27.0/kind-$platform"
  curl -fsSL --retry 3 "$kind_url" -o "$KIND_BIN.download"
  curl -fsSL --retry 3 "$kind_url.sha256sum" -o "$KIND_BIN.sha256sum"
  python3 - "$KIND_BIN.download" "$KIND_BIN.sha256sum" <<'PY'
import hashlib, pathlib, sys
actual = hashlib.sha256(pathlib.Path(sys.argv[1]).read_bytes()).hexdigest()
expected = pathlib.Path(sys.argv[2]).read_text().split()[0]
if actual != expected:
    raise SystemExit("Kind checksum mismatch")
PY
  mv "$KIND_BIN.download" "$KIND_BIN"
  chmod 700 "$KIND_BIN"
fi
if ! "$KIND_BIN" get clusters | awk '$0 == "keepalive-p0" {found=1} END {exit !found}'; then
  python3 - <<'PY'
import socket
for port in (16443, 18081, 18428, 19428):
    with socket.socket() as sock:
        try:
            sock.bind(("127.0.0.1", port))
        except OSError:
            raise SystemExit(f"Required local lab port {port} is already in use")
PY
  "$KIND_BIN" create cluster --name "$LAB_CLUSTER" --config "$LAB_DIR/kind.yaml" \
    --kubeconfig "$STATE_DIR/kubeconfig" \
    --image kindest/node:v1.32.2@sha256:f226345927d7e348497136874b6d207e0b32cc52154ad8323129352923a3142f --wait 120s
elif [[ ! -f "$STATE_DIR/kubeconfig" ]]; then
  "$KIND_BIN" get kubeconfig --name "$LAB_CLUSTER" > "$STATE_DIR/kubeconfig"
fi
chmod 600 "$STATE_DIR/kubeconfig"
k config set-cluster kind-keepalive-p0 --tls-server-name keepalive-p0-control-plane >/dev/null
k apply -f "$LAB_DIR/manifests/namespace.yaml"
guard_lab
docker build --target healthy -f "$LAB_DIR/app/Dockerfile" -t keepalive-p0-app:1 "$LAB_DIR"
docker build --target regression -f "$LAB_DIR/app/Dockerfile" -t keepalive-p0-app:2 "$LAB_DIR"
# Reuse the host's small PostgreSQL image if present; never prune unrelated images.
docker pull postgres:17-alpine
docker pull victoriametrics/victoria-metrics:v1.110.0
docker pull victoriametrics/victoria-logs:v1.3.2-victorialogs
# Export only the native platform: Docker's containerd image store can retain a
# multiarch index without other architectures' blobs; Kind --all-platforms then fails.
docker_platform="linux/$(docker version --format '{{.Server.Arch}}')"
for image in keepalive-p0-app:1 keepalive-p0-app:2 postgres:17-alpine \
  victoriametrics/victoria-metrics:v1.110.0 victoriametrics/victoria-logs:v1.3.2-victorialogs; do
  docker image save --platform "$docker_platform" -o "$STATE_DIR/image.tar" "$image"
  "$KIND_BIN" load image-archive --name "$LAB_CLUSTER" "$STATE_DIR/image.tar"
done
rm -f "$STATE_DIR/image.tar" "$STATE_DIR/app-test.tar"
if ! k get secret lab-db >/dev/null 2>&1; then
  python3 - "$STATE_DIR/db-password" <<'PY'
import pathlib, secrets, sys
pathlib.Path(sys.argv[1]).write_text(secrets.token_urlsafe(24))
PY
  k create secret generic lab-db --from-file=password="$STATE_DIR/db-password" >/dev/null
  rm "$STATE_DIR/db-password"
fi
k apply -f "$LAB_DIR/manifests/rbac.yaml" -f "$LAB_DIR/manifests/apps.yaml" -f "$LAB_DIR/manifests/observability.yaml"
for deployment in postgres orders storefront loadgen victoriametrics victorialogs; do
  k rollout status "deployment/$deployment" --timeout=180s
done
"$LAB_DIR/export-connection.sh"
python3 "$LAB_DIR/checker.py" --wait 60 --consecutive 3 | tee "$STATE_DIR/evidence/setup-baseline.jsonl"
echo "Lab ready: http://127.0.0.1:18081/checkout"
echo "Private connector data: $STATE_DIR/connector.json"
