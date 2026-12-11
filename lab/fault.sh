#!/usr/bin/env bash
# Operator-only fault injector. NEVER include this file in an AI diagnostic prompt.
set -euo pipefail
source "$(dirname "$0")/common.sh"
scenario="${1:-}"
case "$scenario" in
  crashloop|oom|bad-config|dependency|service-selector|target-port|latency|http500|multiple|ssh-service|reset) ;;
  *) echo "Usage: $0 {crashloop|oom|bad-config|dependency|service-selector|target-port|latency|http500|multiple|ssh-service|reset}" >&2; exit 2 ;;
esac
guard_lab
mkdir -p "$STATE_DIR/evidence"
python3 - "$scenario" >> "$STATE_DIR/evidence/fault-events.jsonl" <<'PY'
from datetime import datetime, timezone
import json, sys
print(json.dumps({"timestamp": datetime.now(timezone.utc).isoformat(), "operator_action": sys.argv[1]}))
PY
case "$scenario" in
  crashloop)
    k set env deployment/orders DATABASE_PORT=not-a-port
    ;;
  oom)
    k patch deployment orders --type=strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"orders","resources":{"requests":{"memory":"8Mi"},"limits":{"memory":"12Mi"}}}]}}}}'
    ;;
  bad-config)
    k set env deployment/orders DATABASE_HOST=postgres-missing
    ;;
  dependency)
    k scale deployment/postgres --replicas=0
    ;;
  service-selector)
    k patch service orders --type=merge -p '{"spec":{"selector":{"app":"orders-missing"}}}'
    ;;
  target-port)
    k patch service orders --type=strategic -p '{"spec":{"ports":[{"port":8080,"targetPort":8099}]}}'
    ;;
  latency)
    k set env deployment/orders LATENCY_MS=1800
    ;;
  http500)
    k set image deployment/orders orders=keepalive-p0-app:2
    ;;
  multiple)
    k set env deployment/orders DATABASE_HOST=postgres-missing
    k patch service storefront --type=merge -p '{"spec":{"selector":{"app":"storefront-missing"}}}'
    ;;
  ssh-service)
    [[ "$(docker inspect --format '{{ index .Config.Labels "keepalive.ai/lab" }}' keepalive-p0-ssh)" == keepalive-p0 ]] || {
      echo "Refusing an unowned SSH target" >&2; exit 2;
    }
    docker exec --user lab keepalive-p0-ssh /usr/local/bin/lab-service stop
    ;;
  reset)
    # Explicit fixture reset is an operator test action, never an autonomous fix.
    k set env deployment/orders DATABASE_HOST- DATABASE_PORT- LATENCY_MS- PORT-
    k patch deployment orders --type=strategic -p '{"spec":{"template":{"spec":{"containers":[{"name":"orders","image":"keepalive-p0-app:1","command":null,"args":null,"resources":{"requests":{"cpu":"20m","memory":"32Mi"},"limits":{"cpu":"300m","memory":"128Mi"}}}]}}}}'
    k patch service orders --type=merge -p '{"spec":{"selector":{"app":"orders"},"ports":[{"name":"http","port":8080,"targetPort":8080}]}}'
    k patch service storefront --type=merge -p '{"spec":{"selector":{"app":"storefront"}}}'
    k patch configmap orders-config --type=merge -p '{"data":{"DATABASE_HOST":"postgres","DATABASE_PORT":"5432","LATENCY_MS":"0"}}'
    k scale deployment/postgres --replicas=1
    for deployment in postgres orders storefront; do
      k rollout status "deployment/$deployment" --timeout=120s
    done
    python3 "$LAB_DIR/checker.py" --wait 90 --consecutive 3
    ;;
esac
