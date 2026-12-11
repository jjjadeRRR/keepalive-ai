#!/usr/bin/env bash
# Isolated Playwright CLI session. Never prints auth material or starts recovery.
set -euo pipefail
LAB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PW_LAB_EVIDENCE="$LAB_DIR/.state/evidence/browser"
PW_LAB_CLI="/Users/vlascut/.codex/skills/playwright/scripts/playwright_cli.sh"
umask 077
mkdir -p "$PW_LAB_EVIDENCE"
chmod 700 "$PW_LAB_EVIDENCE"
command -v npx >/dev/null || { echo 'npx is required for Playwright CLI' >&2; exit 1; }
cd "$PW_LAB_EVIDENCE"
if [[ "${1:-}" == auth ]]; then
  python3 - "$LAB_DIR/.state/admin.jwt" "$PW_LAB_EVIDENCE/auth-state.json" <<'PY'
import json, pathlib, sys
token = pathlib.Path(sys.argv[1]).read_text().strip()
if not token:
    raise SystemExit('Missing admin JWT')
state = {'cookies': [], 'origins': [{'origin': 'http://127.0.0.1:8088', 'localStorage': [
    {'name': 'aiops_auth_token', 'value': token}, {'name': 'aiops_auth_user', 'value': 'admin'}]}]}
path = pathlib.Path(sys.argv[2])
path.write_text(json.dumps(state))
path.chmod(0o600)
PY
  trap 'rm -f "$PW_LAB_EVIDENCE/auth-state.json"' EXIT
  "$PW_LAB_CLI" -s=keepalive-lab-check state-load "$PW_LAB_EVIDENCE/auth-state.json"
else
  "$PW_LAB_CLI" -s=keepalive-lab-check "$@"
fi
