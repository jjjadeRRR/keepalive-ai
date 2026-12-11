#!/usr/bin/env python3
"""Configure the local lab through Akmatori's admin API. Start is opt-in.

Reads ADMIN_PASSWORD from the local .env without sourcing shell code. Credentials
are sent only to the selected API and stored only in private local state files.
No infrastructure credentials are put in the worker registration or stdout.
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import secrets
import shlex
import sys
import urllib.error
import urllib.parse
import urllib.request

LAB = Path(__file__).resolve().parent
TOOL_NAMES = {"kubernetes": ("KEEPALIVE Local Kubernetes", "keepalive-lab-kubernetes"),
              "ssh": ("KEEPALIVE Local SSH", "keepalive-lab-ssh")}


class ConnectError(Exception):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, response, code, message, headers, new_url):
        return None


class API:
    def __init__(self, base):
        parsed = urllib.parse.urlsplit(base)
        if (parsed.scheme not in ("http", "https") or not parsed.hostname or parsed.username
                or parsed.password or parsed.query or parsed.fragment or parsed.path not in ("", "/")):
            raise ConnectError("--api must be an HTTP(S) origin without credentials, path or query")
        self.base = base.rstrip("/")
        self.token = ""
        # Reject redirects so POST credentials and Authorization cannot move to another origin.
        self.opener = urllib.request.build_opener(NoRedirect())

    def request(self, method, path, body=None):
        headers = {"Content-Type": "application/json", "Accept": "application/json"}
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        request = urllib.request.Request(self.base + path, method=method, headers=headers,
            data=None if body is None else json.dumps(body).encode())
        try:
            with self.opener.open(request, timeout=70) as response:
                payload = response.read(2 * 1024 * 1024 + 1)
                if len(payload) > 2 * 1024 * 1024:
                    raise ConnectError("API response exceeded the size bound")
                return json.loads(payload) if payload else None
        except urllib.error.HTTPError as error:
            # Never include response bodies: an error handler could echo credentials.
            raise ConnectError(f"API returned HTTP {error.code} for {method} {path}") from None
        except urllib.error.URLError:
            raise ConnectError("API unavailable; start Akmatori before running bootstrap") from None
        except (json.JSONDecodeError, UnicodeDecodeError):
            raise ConnectError(f"API returned invalid JSON for {method} {path}") from None


def write_private(path, value):
    temporary = path.with_name(path.name + ".tmp-" + secrets.token_hex(6))
    try:
        descriptor = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(descriptor, "w") as stream:
            stream.write(value)
        os.replace(temporary, path)
        path.chmod(0o600)
    finally:
        temporary.unlink(missing_ok=True)


def admin_password(path):
    if path.stat().st_mode & 0o077:
        raise ConnectError("The environment file contains credentials; require mode 0600")
    for line in path.read_text().splitlines():
        key, separator, value = line.partition("=")
        if separator and key.strip().removeprefix("export ") == "ADMIN_PASSWORD":
            parts = shlex.split(value.strip(), comments=True)
            if len(parts) != 1 or not parts[0]:
                raise ConnectError("ADMIN_PASSWORD is empty or invalid in the environment file")
            return parts[0]
    raise ConnectError("ADMIN_PASSWORD is missing from the environment file")


def find_tool(tools, kind):
    name, logical = TOOL_NAMES[kind]
    matches = [tool for tool in (tools or []) if tool.get("logical_name") == logical or tool.get("name") == name]
    if len(matches) > 1:
        raise ConnectError("Multiple lab connectors match; resolve duplicates in the dashboard")
    return matches[0] if matches else None


def upsert_tool(api, kind, type_id, settings, existing):
    name, logical = TOOL_NAMES[kind]
    body = {"name": name, "logical_name": logical, "settings": settings}
    if existing:
        if existing.get("tool_type_id") != type_id:
            raise ConnectError("A named lab connector has the wrong tool type; refusing to overwrite it")
        result = api.request("PUT", f'/api/tools/{existing["id"]}', {**body, "enabled": True})
    else:
        result = api.request("POST", "/api/tools", {**body, "tool_type_id": type_id})
    return result["id"]


def ssh_settings(api, source, existing):
    if source.get("host") != "keepalive-p0-ssh" or source.get("username") != "lab":
        raise ConnectError("Refusing a non-lab SSH target")
    if not source.get("host_key") or not source.get("private_key"):
        raise ConnectError("Run lab/setup-ssh.sh to export the private key and public host pin")
    # Upstream PUT settings always preserves ssh_keys; use dedicated key endpoints
    # for newly rotated material rather than silently retaining an obsolete key.
    key_suffix = hashlib.sha256(source["private_key"].encode()).hexdigest()[:16]
    key_name = "KEEPALIVE lab key " + key_suffix
    key_id = "keepalive-lab-" + key_suffix
    key = {"id": key_id, "name": key_name, "private_key": source["private_key"], "is_default": True}
    if existing:
        keys = api.request("GET", f'/api/tools/{existing["id"]}/ssh-keys') or []
        matches = [entry for entry in keys if entry.get("name") == key_name]
        if len(matches) > 1:
            raise ConnectError("Multiple matching lab SSH keys; resolve them in the dashboard")
        if matches:
            key_id = matches[0]["id"]
        else:
            created = api.request("POST", f'/api/tools/{existing["id"]}/ssh-keys',
                {"name": key_name, "private_key": source["private_key"], "is_default": True})
            key_id = created["id"]
    settings = {"ssh_hosts": [{"hostname": "keepalive-p0-ssh", "address": source["host"],
                "user": source["username"], "port": source.get("port", 22), "key_id": key_id,
                "host_key": source["host_key"], "allow_write_commands": False}],
            "ssh_known_hosts_policy": "strict",
            "ssh_allowed_commands": "/usr/local/bin/lab-service restart\n",
            "allow_adhoc_connections": False, "adhoc_allow_write_commands": False,
            "ssh_command_timeout": 30, "ssh_connection_timeout": 10,
            "read_host_document": False, "ssh_debug": False}
    if not existing:
        settings["ssh_keys"] = [key]
    return settings


def configure(args):
    api = API(args.api)
    state = args.state_dir
    state.mkdir(parents=True, exist_ok=True)
    state.chmod(0o700)
    kubernetes = json.loads((state / "connector.json").read_text())
    ssh = json.loads((state / "ssh-connector.json").read_text())
    if (kubernetes.get("server") != "https://keepalive-p0-control-plane:6443"
            or kubernetes.get("namespaces") != ["keepalive-lab"]):
        raise ConnectError("Refusing a non-lab Kubernetes target or namespace")
    certificate = base64.b64decode(kubernetes["ca_data"], validate=True).decode()
    login = api.request("POST", "/auth/login", {"username": "admin", "password": admin_password(args.env_file)})
    if not isinstance(login.get("token"), str) or not login["token"]:
        raise ConnectError("Login did not return an admin token")
    api.token = login["token"]
    write_private(state / "admin.jwt", api.token + "\n")
    initial = api.request("GET", "/api/keepalive/status")
    if initial.get("mode") == "running":
        raise ConnectError("Autonomous mode is running; pause it before changing lab configuration")
    types = api.request("GET", "/api/tool-types") or []
    type_ids = {row["name"]: row["id"] for row in types}
    if "kubernetes" not in type_ids or "ssh" not in type_ids:
        raise ConnectError("Kubernetes/SSH tool types unavailable; wait for MCP Gateway schema registration")
    tools = api.request("GET", "/api/tools") or []
    kube_id = upsert_tool(api, "kubernetes", type_ids["kubernetes"], {
        "k8s_url": kubernetes["server"], "k8s_token": kubernetes["token"],
        "k8s_ca_cert": certificate, "k8s_verify_ssl": True, "k8s_timeout": 15},
        find_tool(tools, "kubernetes"))
    existing_ssh = find_tool(tools, "ssh")
    if existing_ssh and existing_ssh.get("tool_type_id") != type_ids["ssh"]:
        raise ConnectError("The named lab SSH connector has the wrong tool type")
    ssh_id = upsert_tool(api, "ssh", type_ids["ssh"], ssh_settings(api, ssh, existing_ssh), existing_ssh)
    checks = kubernetes["http_checks"]
    if args.ssh_http_check:
        checks.append({"name": "ssh-answer", "url": ssh["http_url"], "namespace": "keepalive-lab",
                       "expect_body": '\"answer\":42', "max_latency_ms": 1000})
    config = {"kubernetes_instance_id": kube_id, "ssh_instance_id": ssh_id,
        "namespaces": ["keepalive-lab"], "http_checks": checks, "interval_seconds": 5,
        "max_attempts": 3, "verification_successes": 3}
    api.request("PUT", "/api/keepalive/config", config)
    cache_path = state / "bootstrap.json"
    cache = json.loads(cache_path.read_text()) if cache_path.exists() else {}
    candidates = [worker for worker in (initial.get("workers") or [])
        if worker.get("name") == args.worker_name and worker.get("provider") == "codex" and not worker.get("revoked")]
    cached = [worker for worker in candidates if worker.get("id") == cache.get("worker_id")]
    token_file = state / "worker.token"
    reused = bool(cached and cache.get("api") == api.base and token_file.exists() and token_file.read_text().strip())
    if reused:
        worker_id = cached[0]["id"]
        token_file.chmod(0o600)
    else:
        if candidates:
            raise ConnectError("A named worker exists without matching local token state; revoke it in the dashboard or choose --worker-name")
        worker = api.request("POST", "/api/keepalive/workers", {"name": args.worker_name,
            "provider": "codex", "model": args.model, "reasoning": args.reasoning})
        worker_id = worker["id"]
        write_private(token_file, worker["token"] + "\n")
    metadata = {"api": api.base, "kubernetes_instance_id": kube_id, "ssh_instance_id": ssh_id,
        "worker_id": worker_id, "worker_name": args.worker_name, "provider": "codex",
        "requested_model": args.model, "requested_reasoning": args.reasoning,
        "ssh_host_key_policy": "strict", "state": "configured"}
    write_private(cache_path, json.dumps(metadata, indent=2) + "\n")
    if args.start:
        mode = api.request("POST", "/api/keepalive/control", {"action": "start"})["mode"]
    else:
        mode = initial.get("mode", "unknown")
    return {"kubernetes_instance_id": kube_id, "ssh_instance_id": ssh_id, "worker_id": worker_id,
            "worker_reused": reused, "status": "configured", "mode": mode}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api", default="http://127.0.0.1:8088")
    parser.add_argument("--env-file", type=Path, default=LAB.parent / ".env")
    parser.add_argument("--state-dir", type=Path, default=LAB / ".state")
    parser.add_argument("--worker-name", default="local-codex")
    parser.add_argument("--model", default="gpt-6.2-sol", help="model used when creating a new worker registration")
    parser.add_argument("--reasoning", choices=("low", "medium", "high", "xhigh"), default="medium")
    parser.add_argument("--ssh-http-check", action="store_true", help="also monitor the separate SSH demo HTTP service")
    parser.add_argument("--start", action="store_true", help="explicitly start autonomous mode after configuration")
    args = parser.parse_args()
    try:
        print(json.dumps(configure(args), separators=(",", ":")))
        return 0
    except (ConnectError, OSError, ValueError, KeyError) as error:
        # Only locally authored messages or non-payload parser/file errors reach stderr.
        print("Bootstrap failed: " + str(error), file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
