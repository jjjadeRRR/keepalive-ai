"""Recovery evidence must separate independent health from agent execution."""
import json
from pathlib import Path
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from checker import SSH_EXPECTED, probe
from recovery_test import verified_recovery_tasks


class RecoveryEvidenceTests(unittest.TestCase):
    def test_self_recovery_is_not_agent_assisted_recovery(self):
        transient = {"id": 1, "status": "resolved", "verified_at": "2026-12-12T00:00:00Z",
                     "attempts": 0, "worker_id": ""}
        self.assertEqual(verified_recovery_tasks([transient]), [])
        self.assertEqual(verified_recovery_tasks([{**transient, "attempts": 1}]), [])
        self.assertEqual(verified_recovery_tasks([{**transient, "worker_id": "worker"}]), [])

    def test_worker_result_alone_is_not_independent_verification(self):
        completed = {"id": 2, "status": "verifying", "attempts": 1, "worker_id": "worker"}
        self.assertEqual(verified_recovery_tasks([completed]), [])
        self.assertEqual(verified_recovery_tasks([{**completed, "status": "resolved"}]), [])
        verified = {**completed, "status": "resolved", "verified_at": "2026-12-12T00:00:00Z"}
        self.assertEqual(verified_recovery_tasks([verified]), [verified])

    def test_ssh_functional_probe_checks_exact_business_result(self):
        response_body = dict(SSH_EXPECTED)

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps(response_body).encode())

            def log_message(self, *_):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            url = f"http://127.0.0.1:{server.server_port}/answer"
            self.assertTrue(probe(url, expected_body=SSH_EXPECTED)["ok"])
            response_body["answer"] = 0
            self.assertFalse(probe(url, expected_body=SSH_EXPECTED)["ok"])
            # A checkout check must not accidentally accept an SSH response.
            self.assertFalse(probe(url)["ok"])
        finally:
            server.shutdown()
            server.server_close()
            thread.join()
