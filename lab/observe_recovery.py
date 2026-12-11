#!/usr/bin/env python3
"""Observe an existing recovery task independently; never inject or repair faults."""
import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import time
import urllib.request
from checker import probe


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--api-url', default='http://127.0.0.1:8088')
    parser.add_argument('--api-token-file', type=Path, default=Path(__file__).parent / '.state/admin.jwt')
    parser.add_argument('--task-id', type=int, required=True)
    parser.add_argument('--url', default='http://127.0.0.1:18081/checkout')
    parser.add_argument('--timeout', type=int, default=480)
    parser.add_argument('--evidence-dir', type=Path)
    args = parser.parse_args()
    stamp = datetime.now(timezone.utc).strftime('%Y%m%dT%H%M%SZ')
    evidence = args.evidence_dir or Path(__file__).parent / '.state/evidence' / ('resumed-' + stamp)
    evidence.mkdir(parents=True, mode=0o700, exist_ok=False)
    token = args.api_token_file.read_text().strip()
    started = time.monotonic()
    consecutive = 0
    report = {'kind': 'independent observation of an existing task', 'task_id': args.task_id,
              'started_at': datetime.now(timezone.utc).isoformat(), 'driver_performed_repairs': False,
              'recovered': False, 'server_verified': False, 'evidence_dir': str(evidence)}
    previous_state = None
    while time.monotonic() - started < args.timeout:
        check = probe(args.url)
        consecutive = consecutive + 1 if check['ok'] else 0
        request = urllib.request.Request(args.api_url.rstrip('/') + '/api/keepalive/status',
                                         headers={'Authorization': 'Bearer ' + token})
        with urllib.request.urlopen(request, timeout=10) as response:
            status = json.load(response)
        task = next((t for t in status.get('tasks', []) if t['id'] == args.task_id), None)
        sample = {'timestamp': datetime.now(timezone.utc).isoformat(), 'check': check, 'task': task,
                  'operations': [o for o in status.get('operations', []) if o['task_id'] == args.task_id]}
        with (evidence / 'observations.jsonl').open('a') as output:
            output.write(json.dumps(sample) + '\n')
        state = (task or {}).get('status')
        if state != previous_state:
            print(json.dumps({'task_id': args.task_id, 'state': state,
                              'elapsed_seconds': round(time.monotonic() - started, 3)}), flush=True)
            previous_state = state
        if consecutive >= 3 and state == 'resolved':
            report.update(recovered=True, server_verified=True,
                          observation_seconds=round(time.monotonic() - started, 3),
                          verified_at=task.get('verified_at'), attempts=task.get('attempts'),
                          completed_operations=len([o for o in sample['operations'] if o['status'] == 'completed']))
            break
        time.sleep(1)
    if not report['recovered']:
        report['error'] = 'Existing task did not reach independent functional and server verification'
    (evidence / 'report.json').write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps(report, indent=2), flush=True)
    return 0 if report['recovered'] else 1


if __name__ == '__main__':
    raise SystemExit(main())
