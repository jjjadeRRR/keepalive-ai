"""Independent checker contract and namespace guard. No Kubernetes is needed."""
import json
import os
from pathlib import Path
import subprocess
import sys
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LAB = Path(__file__).resolve().parents[1]
GOOD = {"status": "ok", "checkout": {"sku": "coffee", "quantity": 2,
        "unit_price_cents": 700, "total_cents": 1400, "currency": "RUB"}}


class CheckerTests(unittest.TestCase):
    def run_checker(self, body, status=200, delay=0, latency=1000):
        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                time.sleep(delay)
                self.send_response(status)
                self.end_headers()
                self.wfile.write(json.dumps(body).encode())
            def log_message(self, *_):
                pass
        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            return subprocess.run([sys.executable, str(LAB / "checker.py"),
                "--url", f"http://127.0.0.1:{server.server_port}/checkout",
                "--max-latency-ms", str(latency)], capture_output=True, text=True)
        finally:
            server.shutdown()
            server.server_close()
            thread.join()

    def test_real_checkout_response_passes(self):
        result = self.run_checker(GOOD)
        self.assertEqual(result.returncode, 0, result.stderr + result.stdout)
        self.assertTrue(json.loads(result.stdout)["ok"])

    def test_success_status_with_wrong_price_is_not_recovery(self):
        result = self.run_checker({"status": "ok", "checkout": {**GOOD["checkout"], "total_cents": 1}})
        self.assertEqual(result.returncode, 1, result.stderr + result.stdout)
        self.assertFalse(json.loads(result.stdout)["ok"])

    def test_dependency_error_is_not_recovery(self):
        result = self.run_checker({"error": "dependency unavailable"}, status=503)
        self.assertEqual(result.returncode, 1, result.stderr + result.stdout)

    def test_slow_correct_response_is_not_recovery(self):
        result = self.run_checker(GOOD, delay=0.05, latency=10)
        self.assertEqual(result.returncode, 1, result.stderr + result.stdout)
        self.assertEqual(json.loads(result.stdout)["error"], "latency limit exceeded")

    def test_unexpected_json_shape_returns_failed_probe(self):
        result = self.run_checker(["ok"])
        self.assertEqual(result.returncode, 1, result.stderr + result.stdout)
        self.assertFalse(json.loads(result.stdout)["ok"])


class GuardTests(unittest.TestCase):
    def test_wrong_cluster_refused_before_any_kubernetes_access(self):
        result = subprocess.run(["bash", str(LAB / "fault.sh"), "crashloop"],
            env={**os.environ, "KEEPALIVE_LAB_CLUSTER": "production"}, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Refusing non-lab cluster", result.stderr)

    def test_wrong_namespace_refused_before_any_kubernetes_access(self):
        result = subprocess.run(["bash", str(LAB / "fault.sh"), "crashloop"],
            env={**os.environ, "KEEPALIVE_LAB_NAMESPACE": "default"}, capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Refusing non-lab namespace", result.stderr)


if __name__ == "__main__":
    unittest.main()
