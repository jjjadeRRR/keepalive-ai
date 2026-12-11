#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
guard_lab
umask 077
mkdir -p "$STATE_DIR/ssh" "$STATE_DIR/evidence"
if [[ ! -f "$STATE_DIR/ssh/id_ed25519" ]]; then
  ssh-keygen -q -t ed25519 -N '' -C keepalive-local-lab -f "$STATE_DIR/ssh/id_ed25519"
fi
docker build -t keepalive-p0-ssh:1 "$LAB_DIR/ssh"
if docker inspect keepalive-p0-ssh >/dev/null 2>&1; then
  [[ "$(docker inspect --format '{{ index .Config.Labels "keepalive.ai/lab" }}' keepalive-p0-ssh)" == keepalive-p0 ]] || {
    echo "Refusing to reuse an unowned SSH container" >&2; exit 2;
  }
  docker start keepalive-p0-ssh >/dev/null
else
  docker run -d --name keepalive-p0-ssh --label keepalive.ai/lab=keepalive-p0 \
    --network kind --memory 96m --cpus .3 --pids-limit 64 \
    -p 127.0.0.1:18022:22 -p 127.0.0.1:18082:8080 \
    -v "$STATE_DIR/ssh/id_ed25519.pub:/run/lab-authorized-key:ro" keepalive-p0-ssh:1 >/dev/null
fi
# Read the public host key through Docker to pin it, rather than blindly trusting the network.
for attempt in $(seq 1 30); do
  if docker exec keepalive-p0-ssh test -f /etc/ssh/ssh_host_ed25519_key.pub; then break; fi
  sleep .2
done
docker exec keepalive-p0-ssh cat /etc/ssh/ssh_host_ed25519_key.pub > "$STATE_DIR/ssh/host_ed25519.pub"
python3 - "$STATE_DIR" <<'PY'
import base64, hashlib, json, pathlib, sys
state = pathlib.Path(sys.argv[1])
host_key = (state / "ssh/host_ed25519.pub").read_text().split()
known_hosts = ' '.join(["[127.0.0.1]:18022,keepalive-p0-ssh", *host_key[:2]]) + '\n'
(state / "ssh/known_hosts").write_text(known_hosts)
data = {"name": "KEEPALIVE local SSH lab", "host": "keepalive-p0-ssh", "port": 22,
        "username": "lab", "private_key": (state / "ssh/id_ed25519").read_text(),
        "host_key": ' '.join(host_key[:2]),
        "host_key_fingerprint": "SHA256:" + base64.b64encode(hashlib.sha256(base64.b64decode(host_key[1])).digest()).decode().rstrip('='),
        "host_endpoint": "127.0.0.1:18022", "http_url": "http://keepalive-p0-ssh:8080/answer",
        "allowed_write_commands": ["/usr/local/bin/lab-service restart"],
        "read_commands": ["uname -a", "cat /etc/os-release", "/usr/local/bin/lab-service status"]}
(state / "ssh-connector.json").write_text(json.dumps(data, indent=2) + '\n')
(state / "ssh-connector.json").chmod(0o600)
PY
for attempt in $(seq 1 30); do
  if ssh -o BatchMode=yes -o ConnectTimeout=2 -o StrictHostKeyChecking=yes \
      -o UserKnownHostsFile="$STATE_DIR/ssh/known_hosts" -i "$STATE_DIR/ssh/id_ed25519" \
      -p 18022 lab@127.0.0.1 true >/dev/null 2>&1; then break; fi
  sleep .2
done
ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$STATE_DIR/ssh/known_hosts" \
  -i "$STATE_DIR/ssh/id_ed25519" -p 18022 lab@127.0.0.1 \
  'uname -a; cat /etc/os-release; /usr/local/bin/lab-service status; /usr/local/bin/lab-service restart; /usr/local/bin/lab-service status' \
  | tee "$STATE_DIR/evidence/ssh-connection-and-restart.log"
python3 - <<'PY'
import json, urllib.request
with urllib.request.urlopen("http://127.0.0.1:18082/answer", timeout=3) as response:
    result = json.load(response)
if result != {"service": "ssh-demo", "answer": 42}:
    raise SystemExit("SSH service functional check failed")
print("SSH service independent HTTP check passed")
PY
echo "Private SSH connector data: $STATE_DIR/ssh-connector.json"
