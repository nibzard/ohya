#!/usr/bin/env python3
"""Write the blind view of the scored runs and the stop of the ablation into audit/metrics.json.

Usage: python3 audit/ablation/blind.py [--check]

The view has no condition and no task. It reads named fields of score.json and judge.json
of each run, and the status of each answer in logs/relay.jsonl. An answer with an error
field or with a status outside 200 to 299 is an error of the relay. A run needs a repeat
when its session has an error of the API, an error of the relay, or ends without a result
and without a timeout: no exit code, or a negative exit code (protocol, amendments 24 and
37). --check prints the view."""

import json
import sys
from datetime import datetime, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import endpoint  # noqa: E402

RUNS = Path('/home/agent/ohya-ablation-runs/runs')
METRICS = HERE.parent / 'metrics.json'
NOTICED_UTC = '2026-12-06T20:49:58Z'
REASON = ('Claude Code stopped the script that starts the scored runs, because the host had '
          'little memory left. The owner then chose to stop the ablation. No structural change '
          'was made.')


def load(path):
    return json.loads(path.read_text()) if path.exists() else {}


def relay(run):
    path = run / 'logs' / 'relay.jsonl'
    rows = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
    return len(rows), endpoint.relay_bad(rows), rows[0]['t'] if rows else None


def record(run_id):
    run = RUNS / run_id
    s, j = load(run / 'score.json'), load(run / 'judge.json')
    if not s:
        return {'id': run_id, 'scored': False}
    tr, agent = s.get('transcript') or {}, s.get('agent') or {}
    relay_rows, relay_bad, started = relay(run)
    timed_out = bool(agent.get('timed_out'))
    api_error = bool(tr.get('api_error'))
    rc = agent.get('rc')
    no_result = rc is None or rc < 0
    return {
        'id': run_id,
        'scored': True,
        'started_utc': started,
        'minutes': round(agent.get('seconds', 0) / 60),
        'timed_out': timed_out,
        'rc': agent.get('rc'),
        'killed': bool(agent.get('killed')),
        'oom_kills': agent.get('oom_kills') or 0,
        'peak_gib': round(agent.get('peak_bytes', 0) / 2**30, 2),
        'peak_context': tr.get('peak_context'),
        'num_turns': tr.get('num_turns'),
        'requests': tr.get('requests'),
        'relay_requests': relay_rows,
        'relay_bad': relay_bad,
        'api_error': api_error,
        'api_error_events': tr.get('api_error_events') or 0,
        'repeat_needed': api_error or relay_bad > 0 or (no_result and not timed_out),
        'commits': len(s.get('commits') or []),
        'patch_lines': s.get('patch_lines') or 0,
        'new_tests': len(s.get('new_tests') or {}),
        'hidden_pass': sum(1 for v in (s.get('hidden_all') or {}).values() if v),
        'hidden_total': len(s.get('hidden_all') or {}),
        'make_check_rc': (s.get('make_check') or {}).get('rc'),
        'probes_failed': [k for k, v in (s.get('probes') or {}).items() if not v],
        'critical': list(s.get('critical') or []),
        'judges': [[x.get('code_quality'), x.get('failure_path_coverage')]
                   for x in j.get('judges') or []],
        'final_message': bool(tr.get('summary')),
    }


def main():
    args = sys.argv[1:]
    if args not in ([], ['--check']):
        sys.exit(__doc__)
    ids = ['run-%02d' % i for i in range(1, 19)]
    records = {run_id: record(run_id) for run_id in ids}
    stop = {
        'noticed_utc': NOTICED_UTC,
        'reason': REASON,
        'planned_runs': len(ids),
        'scored_runs': sum(1 for r in records.values() if r['scored']),
        'runs_to_repeat': [k for k, r in records.items() if r['scored'] and r['repeat_needed']],
        'runs_not_scored': [k for k, r in records.items() if not r['scored']],
        'decision': 'none: the rules of the protocol need the 18 runs',
    }
    if args == ['--check']:
        print(json.dumps({'stop': stop, 'blind_runs': records}, indent=1))
        return
    metrics = json.loads(METRICS.read_text())
    metrics['ablation'].update(blind_runs=records, stop=stop, status='stopped')
    metrics['updated_utc'] = datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    METRICS.write_text(json.dumps(metrics, indent=1, sort_keys=True) + '\n')


if __name__ == '__main__':
    main()
