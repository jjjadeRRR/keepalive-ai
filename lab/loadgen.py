"""One functional request/second, metrics and logs at most once per 10 seconds."""
import json
import os
import time
import urllib.request
from checker import probe


def post(url, data, content_type):
    try:
        request = urllib.request.Request(url, data=data, headers={"Content-Type": content_type})
        with urllib.request.urlopen(request, timeout=2) as response:
            response.read(1024)
    except OSError as error:
        print(json.dumps({"event": "observability_write_failed", "error": str(error)}), flush=True)


if __name__ == "__main__":
    buffered_logs = []
    while True:
        result = probe(os.getenv("TARGET_URL", "http://storefront:8080/checkout"))
        print(json.dumps(result, separators=(",", ":")), flush=True)
        buffered_logs.append({"_time": result["timestamp"], "_msg": "checkout probe",
            "service": "storefront", "ok": result["ok"], "status": result["status"],
            "latency_ms": result["latency_ms"], "error": result["error"]})
        if len(buffered_logs) >= 10:
            metrics = f'lab_checkout_success{{namespace="keepalive-lab"}} {int(result["ok"])}\nlab_checkout_latency_ms{{namespace="keepalive-lab"}} {result["latency_ms"]}\n'
            post("http://victoriametrics:8428/api/v1/import/prometheus", metrics.encode(), "text/plain")
            post("http://victorialogs:9428/insert/jsonline?_stream_fields=service",
                 ("\n".join(json.dumps(row) for row in buffered_logs) + "\n").encode(),
                 "application/stream+json")
            buffered_logs.clear()
        time.sleep(1)
