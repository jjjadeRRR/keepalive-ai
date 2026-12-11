#!/usr/bin/env python3
"""Independent functional checkout checker; knows expected business data, not faults."""
import argparse
from datetime import datetime, timezone
import json
import time
import urllib.error
import urllib.request

EXPECTED = {"sku": "coffee", "quantity": 2, "unit_price_cents": 700,
            "total_cents": 1400, "currency": "RUB"}
SSH_EXPECTED = {"service": "ssh-demo", "answer": 42}


def probe(url, max_latency_ms=1000, timeout=4, *, expected_body=None):
    started = time.monotonic()
    result = {"timestamp": datetime.now(timezone.utc).isoformat(), "ok": False,
              "status": 0, "latency_ms": 0, "error": ""}
    try:
        with urllib.request.urlopen(url, timeout=timeout) as response:
            result["status"] = response.status
            data = response.read(65537)
        if len(data) > 65536:
            raise ValueError("response exceeds checker size limit")
        body = json.loads(data)
        if not isinstance(body, dict):
            raise ValueError("checkout response must be a JSON object")
        if expected_body is not None:
            if body != expected_body:
                raise ValueError("response differs from expected business result")
        elif body.get("status") != "ok" or body.get("checkout") != EXPECTED:
            raise ValueError("checkout data differs from expected business result")
        result["ok"] = True
    except urllib.error.HTTPError as error:
        result["status"] = error.code
        result["error"] = "HTTP error"
    except (OSError, ValueError, TypeError) as error:
        result["error"] = str(error)
    result["latency_ms"] = round((time.monotonic() - started) * 1000, 3)
    if result["latency_ms"] > max_latency_ms:
        result["ok"] = False
        result["error"] = "latency limit exceeded"
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", default="http://127.0.0.1:18081/checkout")
    parser.add_argument("--max-latency-ms", type=float, default=1000)
    parser.add_argument("--timeout", type=float, default=4)
    parser.add_argument("--wait", type=float, default=0, help="wait up to this many seconds for health")
    parser.add_argument("--consecutive", type=int, default=1)
    parser.add_argument("--interval", type=float, default=1)
    parser.add_argument("--expect-unhealthy", action="store_true")
    args = parser.parse_args()
    deadline = time.monotonic() + args.wait
    successes = 0
    while True:
        result = probe(args.url, args.max_latency_ms, args.timeout)
        print(json.dumps(result, separators=(",", ":")), flush=True)
        successes = successes + 1 if result["ok"] != args.expect_unhealthy else 0
        if successes >= args.consecutive:
            return 0
        if time.monotonic() >= deadline:
            return 1
        time.sleep(max(0.1, args.interval))


if __name__ == "__main__":
    raise SystemExit(main())
