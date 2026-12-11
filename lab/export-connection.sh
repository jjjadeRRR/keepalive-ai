#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
guard_lab
umask 077
# Credentials are never command-line arguments or stdout; only mode-600 files.
k create token keepalive-operator --duration=48h > "$STATE_DIR/operator.token"
k config view --raw -o json > "$STATE_DIR/kubeconfig.json"
python3 - "$STATE_DIR" <<'PY'
import base64, json, pathlib, shlex, sys
state = pathlib.Path(sys.argv[1])
config = json.loads((state / "kubeconfig.json").read_text())
cluster = next(c["cluster"] for c in config["clusters"] if c["name"] == "kind-keepalive-p0")
token = (state / "operator.token").read_text().strip()
claims = json.loads(base64.urlsafe_b64decode(token.split('.')[1] + '==='))
data = {"name": "KEEPALIVE local lab", "server": "https://keepalive-p0-control-plane:6443",
    "host_server": cluster["server"], "ca_data": cluster["certificate-authority-data"],
    "token": token, "token_expires_unix": claims.get("exp"), "namespaces": ["keepalive-lab"],
    "http_checks": [{"name": "checkout", "url": "http://keepalive-p0-control-plane:30081/checkout",
        "namespace": "keepalive-lab", "expect_body": '\"total_cents\":1400', "max_latency_ms": 1000}],
    "victoriametrics_url": "http://keepalive-p0-control-plane:30428",
    "victorialogs_url": "http://keepalive-p0-control-plane:30429"}
(state / "connector.json").write_text(json.dumps(data, indent=2) + "\n")
operator_config = {"apiVersion": "v1", "kind": "Config", "current-context": "kind-keepalive-p0",
    "clusters": [{"name": "kind-keepalive-p0", "cluster": {"server": cluster["server"],
        "certificate-authority-data": data["ca_data"], "tls-server-name": "keepalive-p0-control-plane"}}],
    "contexts": [{"name": "kind-keepalive-p0", "context": {"cluster": "kind-keepalive-p0",
        "user": "keepalive-operator", "namespace": "keepalive-lab"}}],
    "users": [{"name": "keepalive-operator", "user": {"token": token}}]}
(state / "operator-kubeconfig").write_text(json.dumps(operator_config, indent=2) + "\n")
env = {"KEEPALIVE_KUBE_SERVER": data["server"], "KEEPALIVE_KUBE_TOKEN": token,
       "KEEPALIVE_KUBE_CA_DATA": data["ca_data"], "KEEPALIVE_KUBE_NAMESPACES": "keepalive-lab",
       "KEEPALIVE_HTTP_URL": data["http_checks"][0]["url"],
       "KEEPALIVE_VM_URL": data["victoriametrics_url"], "KEEPALIVE_VLOGS_URL": data["victorialogs_url"]}
(state / "keepalive.env").write_text("\n".join(k + "=" + shlex.quote(v) for k, v in env.items()) + "\n")
for name in ("connector.json", "keepalive.env", "operator.token", "operator-kubeconfig"):
    (state / name).chmod(0o600)
(state / "ca.crt").write_bytes(base64.b64decode(data["ca_data"]))
(state / "ca.crt").chmod(0o600)
(state / "kubeconfig.json").unlink()
PY
echo "Exported private lab connector files (48-hour requested service-account token)."
