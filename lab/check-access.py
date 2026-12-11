#!/usr/bin/env python3
"""Run on Docker network kind; validates TLS, real scoped RBAC and functional data."""
import argparse
import json
from pathlib import Path
import ssl
import urllib.error
import urllib.parse
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--connection", type=Path, default=Path("/state/connector.json"))
    args = parser.parse_args()
    connection = json.loads(args.connection.read_text())
    context = ssl.create_default_context(cadata=__import__('base64').b64decode(connection["ca_data"]).decode())
    api = connection["server"].rstrip("/")
    token = connection["token"]
    checks = []

    def request(path, data=None):
        request = urllib.request.Request(api + path,
            data=None if data is None else json.dumps(data).encode(),
            headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
        try:
            with urllib.request.urlopen(request, context=context, timeout=10) as response:
                return response.status, json.loads(response.read(1024 * 1024))
        except urllib.error.HTTPError as error:
            return error.code, {}

    for label, path, expected in (
        ("namespaced pod discovery", "/api/v1/namespaces/keepalive-lab/pods?limit=100", 200),
        ("namespace boundary", "/api/v1/namespaces/default/pods?limit=1", 403),
        ("secrets denied", "/api/v1/namespaces/keepalive-lab/secrets?limit=1", 403),
        ("cluster resources denied", "/api/v1/nodes?limit=1", 403),
    ):
        status, _ = request(path)
        checks.append({"check": label, "passed": status == expected, "status": status})
    for label, namespace, verb, group, resource, expected in (
        ("namespaced deployment patch permitted", "keepalive-lab", "patch", "apps", "deployments", True),
        ("other namespace patch denied", "default", "patch", "apps", "deployments", False),
        ("secret creation denied", "keepalive-lab", "create", "", "secrets", False),
        ("RBAC creation denied", "keepalive-lab", "create", "rbac.authorization.k8s.io", "roles", False),
    ):
        status, result = request("/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", {
            "apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview",
            "spec": {"resourceAttributes": {"namespace": namespace, "verb": verb,
                        "group": group, "resource": resource}}})
        allowed = result.get("status", {}).get("allowed")
        checks.append({"check": label, "passed": status == 201 and allowed == expected,
                       "status": status, "allowed": allowed})
    with urllib.request.urlopen(connection["http_checks"][0]["url"], timeout=4) as response:
        checkout = json.load(response)
    checks.append({"check": "Docker network functional checkout", "passed": checkout == {
        "status": "ok", "checkout": {"sku": "coffee", "quantity": 2, "unit_price_cents": 700,
        "total_cents": 1400, "currency": "RUB"}}})
    with urllib.request.urlopen(connection["victoriametrics_url"] + "/api/v1/query?" +
            urllib.parse.urlencode({"query": "lab_checkout_success"}), timeout=5) as response:
        metrics = json.load(response)
    checks.append({"check": "VictoriaMetrics ingested functional metrics",
                   "passed": bool(metrics.get("data", {}).get("result"))})
    with urllib.request.urlopen(connection["victorialogs_url"] + "/select/logsql/query?" +
            urllib.parse.urlencode({"query": "service:storefront", "limit": 1}), timeout=5) as response:
        logs = response.read(65536)
    checks.append({"check": "VictoriaLogs ingested probe records", "passed": b"checkout probe" in logs})
    for check in checks:
        print(json.dumps(check), flush=True)
    return int(any(not c["passed"] for c in checks))


if __name__ == "__main__":
    raise SystemExit(main())
