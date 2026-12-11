"""Bootstrap HTTP contract tests. These are not AI or recovery trials."""
import base64
from copy import deepcopy
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest

LAB = Path(__file__).resolve().parents[1]
PASSWORD = "test-password-$-must-not-be-printed"
ADMIN_TOKEN = "test-admin-jwt-secret"
WORKER_TOKEN = "ab" * 32


class ConnectTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.directory = Path(self.temporary.name)
        self.state = self.directory / "state"
        self.state.mkdir()
        self.env = self.directory / ".env"
        self.env.write_text("ADMIN_PASSWORD='" + PASSWORD + "'\n")
        self.env.chmod(0o600)
        (self.state / "connector.json").write_text(json.dumps({
            "server": "https://keepalive-p0-control-plane:6443", "token": "test-kube-secret",
            "ca_data": base64.b64encode(b"test-CA-certificate").decode(), "namespaces": ["keepalive-lab"],
            "http_checks": [{"name": "checkout", "url": "http://keepalive-p0-control-plane:30081/checkout",
                "namespace": "keepalive-lab", "expect_body": '\"total_cents\":1400', "max_latency_ms": 1000}]}))
        (self.state / "ssh-connector.json").write_text(json.dumps({
            "host": "keepalive-p0-ssh", "port": 22, "username": "lab",
            "private_key": "test-private-SSH-key", "host_key": "ssh-ed25519 test-public-pin",
            "http_url": "http://keepalive-p0-ssh:8080/answer"}))
        self.tools = []
        self.workers = []
        self.config = None
        self.mode = "paused"
        self.control_calls = []
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self): self.handle_request()
            def do_POST(self): self.handle_request()
            def do_PUT(self): self.handle_request()
            def log_message(self, *_): pass
            def reply(self, status, value):
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps(value).encode())
            def handle_request(self):
                body = json.loads(self.rfile.read(int(self.headers.get("Content-Length", "0"))) or b"{}")
                if self.path == "/auth/login":
                    if body != {"username": "admin", "password": PASSWORD}:
                        return self.reply(401, {"error": "wrong password"})
                    return self.reply(200, {"token": ADMIN_TOKEN})
                if self.headers.get("Authorization") != "Bearer " + ADMIN_TOKEN:
                    return self.reply(401, {"error": "unauthorized"})
                if self.path == "/api/tool-types":
                    return self.reply(200, [{"id": 4, "name": "kubernetes"}, {"id": 2, "name": "ssh"}])
                if self.path == "/api/keepalive/status":
                    return self.reply(200, {"mode": fixture.mode, "workers": fixture.workers})
                if self.path == "/api/tools" and self.command == "GET":
                    return self.reply(200, fixture.tools)
                if self.path == "/api/tools" and self.command == "POST":
                    tool = {**body, "id": len(fixture.tools) + 10}
                    fixture.tools.append(tool)
                    return self.reply(201, tool)
                if self.path.startswith("/api/tools/"):
                    parts = self.path.split("/")
                    tool = next(t for t in fixture.tools if t["id"] == int(parts[3]))
                    if len(parts) == 5 and parts[4] == "ssh-keys":
                        if self.command == "GET":
                            return self.reply(200, [{k: v for k, v in key.items() if k != "private_key"}
                                for key in tool["settings"]["ssh_keys"]])
                        key = {**body, "id": "added-key-" + str(len(tool["settings"]["ssh_keys"]))}
                        tool["settings"]["ssh_keys"].append(key)
                        return self.reply(201, {k: v for k, v in key.items() if k != "private_key"})
                    # Mimic real upstream: ordinary settings PUT retains stored SSH keys.
                    old_keys = tool["settings"].get("ssh_keys")
                    tool.update(body)
                    if old_keys is not None:
                        tool["settings"]["ssh_keys"] = old_keys
                    return self.reply(200, tool)
                if self.path == "/api/keepalive/config":
                    fixture.config = deepcopy(body)
                    return self.reply(200, {"config": body})
                if self.path == "/api/keepalive/workers":
                    worker = {**body, "id": "worker-1", "revoked": False}
                    fixture.workers.append(worker)
                    return self.reply(201, {"id": "worker-1", "token": WORKER_TOKEN})
                if self.path == "/api/keepalive/control":
                    fixture.control_calls.append(body["action"])
                    fixture.mode = "running"
                    return self.reply(200, {"mode": fixture.mode})
                return self.reply(404, {"error": "unknown route"})

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def tearDown(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()
        self.temporary.cleanup()

    def connect(self, *extra):
        return subprocess.run([sys.executable, str(LAB / "connect.py"),
            "--api", f"http://127.0.0.1:{self.server.server_port}",
            "--env-file", str(self.env), "--state-dir", str(self.state), *extra],
            capture_output=True, text=True)

    def test_bootstrap_limits_rights_keeps_paused_and_does_not_expose_secrets(self):
        result = self.connect("--ssh-http-check")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.control_calls, [])
        self.assertEqual(self.mode, "paused")
        self.assertEqual(self.config["namespaces"], ["keepalive-lab"])
        self.assertEqual(self.config["interval_seconds"], 5)
        self.assertEqual(len(self.config["http_checks"]), 2)
        ssh = next(t["settings"] for t in self.tools if t["tool_type_id"] == 2)
        self.assertFalse(ssh["ssh_hosts"][0]["allow_write_commands"])
        self.assertFalse(ssh["allow_adhoc_connections"])
        self.assertEqual(ssh["ssh_hosts"][0]["host_key"], "ssh-ed25519 test-public-pin")
        self.assertEqual(ssh["ssh_known_hosts_policy"], "strict")
        self.assertEqual(ssh["ssh_allowed_commands"], "/usr/local/bin/lab-service restart\n")
        output = result.stdout + result.stderr
        for secret in (PASSWORD, ADMIN_TOKEN, WORKER_TOKEN, "test-kube-secret", "test-private-SSH-key"):
            self.assertNotIn(secret, output)
        for filename, expected in (("admin.jwt", ADMIN_TOKEN), ("worker.token", WORKER_TOKEN)):
            path = self.state / filename
            self.assertEqual(path.read_text().strip(), expected)
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertNotIn(PASSWORD, (self.state / "bootstrap.json").read_text())

    def test_rerun_reuses_connectors_and_worker_token(self):
        first = self.connect()
        self.assertEqual(first.returncode, 0, first.stderr)
        second = self.connect()
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertEqual(len(self.tools), 2)
        self.assertEqual(len(self.workers), 1)
        self.assertTrue(json.loads(second.stdout)["worker_reused"])

    def test_start_requires_explicit_flag(self):
        result = self.connect("--start")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.control_calls, ["start"])

    def test_key_rotation_uses_key_endpoint_and_repoints_host(self):
        first = self.connect()
        self.assertEqual(first.returncode, 0, first.stderr)
        path = self.state / "ssh-connector.json"
        data = json.loads(path.read_text())
        data["private_key"] = "rotated-private-key"
        path.write_text(json.dumps(data))
        second = self.connect()
        self.assertEqual(second.returncode, 0, second.stderr)
        ssh = next(t["settings"] for t in self.tools if t["tool_type_id"] == 2)
        key = next(k for k in ssh["ssh_keys"] if k["id"] == ssh["ssh_hosts"][0]["key_id"])
        self.assertEqual(key["private_key"], "rotated-private-key")


if __name__ == "__main__":
    unittest.main()
