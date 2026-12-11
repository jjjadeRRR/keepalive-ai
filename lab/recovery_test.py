#!/usr/bin/env python3
"""Blind real-recovery test. Injects a fault, observes independently, never repairs it.

Only the operator's private evidence contains the selected fault. Start the engine
and an authenticated worker first. Do not mount lab/ into the AI worker container.
"""
import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import secrets
import subprocess
import sys
import time
import urllib.request
from checker import probe, SSH_EXPECTED

LAB = Path(__file__).resolve().parent
FAULTS = ("crashloop", "oom", "bad-config", "dependency", "service-selector", "target-port", "latency", "multiple")


def functional_probe(url, scenario):
    if scenario == "ssh-service":
        return probe(url or "http://127.0.0.1:18082/answer", expected_body=SSH_EXPECTED)
    return probe(url or "http://127.0.0.1:18081/checkout")


def verified_recovery_tasks(tasks):
    # A self-healing/transient failure can resolve without any worker. Keep
    # that distinct from an agent-assisted recovery, even when HTTP is healthy.
    return [task for task in tasks if task.get("status") == "resolved" and task.get("verified_at")
            and task.get("worker_id") and (task.get("attempts") or 0) > 0]


def now():
    return datetime.now(timezone.utc).isoformat()


def task_ids(status):
    return {str(task.get("id")) for task in (status.get("tasks") or [])}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-url", required=True, help="Akmatori URL, e.g. http://localhost:8088")
    parser.add_argument("--api-token-file", type=Path, required=True, help="file containing admin JWT; never printed")
    parser.add_argument("--url", help="independent functional endpoint; defaults to checkout or the SSH demo")
    parser.add_argument("--scenario", choices=(*FAULTS, "ssh-service", "random"), default="random")
    parser.add_argument("--timeout", type=int, default=300)
    parser.add_argument("--consecutive", type=int, default=3)
    parser.add_argument("--evidence-dir", type=Path)
    args = parser.parse_args()
    if args.timeout < 10 or args.consecutive < 1:
        parser.error("timeout must be >=10 and consecutive must be positive")
    token = args.api_token_file.read_text().strip()
    evidence = args.evidence_dir or LAB / ".state" / "evidence" / datetime.now(timezone.utc).strftime("recovery-%Y%m%dT%H%M%SZ")
    evidence.mkdir(parents=True, exist_ok=False)
    evidence.chmod(0o700)

    def status():
        request = urllib.request.Request(args.api_url.rstrip("/") + "/api/keepalive/status",
                                         headers={"Authorization": "Bearer " + token})
        with urllib.request.urlopen(request, timeout=5) as response:
            payload = response.read(1024 * 1024 + 1)
            if len(payload) > 1024 * 1024:
                raise ValueError("status exceeds evidence bound")
            return json.loads(payload)

    def append(filename, value):
        with (evidence / filename).open("a") as stream:
            stream.write(json.dumps(value, separators=(",", ":")) + "\n")

    initial_status = status()
    if initial_status.get("mode") not in ("running", "autonomous", "active", "started"):
        raise SystemExit("Start autonomous mode before running this test")
    existing_tasks = task_ids(initial_status)
    scenario = secrets.choice(FAULTS) if args.scenario == "random" else args.scenario
    for _ in range(3):
        baseline = functional_probe(args.url, scenario)
        append("checks.jsonl", baseline)
        if not baseline["ok"]:
            raise SystemExit("Baseline is unhealthy; no fault was injected")
        time.sleep(1)
    report = {"kind": "real autonomous recovery trial", "started_at": now(),
              "injected_at": now(), "first_unhealthy_at": None, "new_task_observed_at": None,
              "recovered_at": None, "recovered": False, "driver_performed_repairs": False,
              "provider_verified": False, "server_verified": False,
              "provider_note": "Check official worker session evidence separately; this driver does not infer AI use from HTTP health."}
    # This file is operator-only; it must never be copied into an agent prompt.
    (evidence / "operator-fault.json").write_text(json.dumps({"scenario": scenario, "injected_at": report["injected_at"]}) + "\n")
    injected = time.monotonic()
    with (evidence / "injection.log").open("w") as log:
        subprocess.run([str(LAB / "fault.sh"), scenario], stdout=log, stderr=subprocess.STDOUT, check=True)
    consecutive = 0
    while time.monotonic() - injected < args.timeout:
        result = functional_probe(args.url, scenario)
        append("checks.jsonl", result)
        if not result["ok"] and report["first_unhealthy_at"] is None:
            report["first_unhealthy_at"] = result["timestamp"]
            report["functional_detection_seconds"] = round(time.monotonic() - injected, 3)
        new_tasks = []
        try:
            current = status()
            new_tasks = [task for task in (current.get("tasks") or []) if str(task.get("id")) not in existing_tasks]
            append("engine-observations.jsonl", {"timestamp": now(), "mode": current.get("mode"),
                "new_tasks": [{k: t.get(k) for k in ("id", "incident_uuid", "status", "worker_id", "attempts", "error", "verified_at")} for t in new_tasks],
                "metrics": current.get("metrics", {})})
            if new_tasks and report["new_task_observed_at"] is None:
                report["new_task_observed_at"] = now()
                report["task_observed_seconds"] = round(time.monotonic() - injected, 3)
        except (OSError, ValueError) as error:
            append("engine-observations.jsonl", {"timestamp": now(), "error": str(error)})
        consecutive = consecutive + 1 if result["ok"] and report["first_unhealthy_at"] else 0
        if consecutive >= args.consecutive and "functional_recovery_seconds" not in report:
            report["functional_recovery_seconds"] = round(time.monotonic() - injected, 3)
        verified = verified_recovery_tasks(new_tasks)
        if consecutive >= args.consecutive and verified:
            report["server_verified"] = True
            report["task_ids"] = [task["id"] for task in verified]
            report["verified_at"] = verified[0]["verified_at"]
            report["recovered_at"] = now()
            report["recovery_seconds"] = round(time.monotonic() - injected, 3)
            report["recovered"] = True
            break
        time.sleep(1)
    if report["first_unhealthy_at"] is None:
        report["error"] = "No functional failure was observed; trial does not prove recovery"
    elif not report["recovered"]:
        report["error"] = "Recovery timeout; faulty state preserved for diagnosis"
    elif report["new_task_observed_at"] is None:
        report["error"] = "HTTP recovered but no engine task was observed; autonomous recovery unproven"
    report["evidence_dir"] = str(evidence)
    (evidence / "report.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(report, indent=2))
    return int(bool(report.get("error")))


if __name__ == "__main__":
    raise SystemExit(main())
