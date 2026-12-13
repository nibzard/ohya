#!/usr/bin/env python3
"""Keep the context tokens of each request of each scored run in audit/metrics.json.

Usage: python3 audit/ablation/curves.py

Run this after `harness.py reveal`. Before the reveal, the mapping of a run to
its task and its condition is blind. The script reads the mapping from
results/summary.json, reads the redacted stream of each run, and writes the
series under metrics.json["ablation"]["context_series"]. The script stops with
exit code 1 and writes nothing when a run has no stream or when its series does
not match its score.
"""
import json
import os
from pathlib import Path

HERE = Path(__file__).resolve().parent
RUNS = Path(os.environ.get('ABLATION_ROOT', '/home/agent/ohya-ablation-runs')) / 'runs'
METRICS = HERE.parent / 'metrics.json'


def context_series(path):
    seen, mid = {}, None
    with open(path, errors='replace') as stream:
        for line in stream:
            try:
                event = json.loads(line)
            except ValueError:
                continue
            if event.get('type') != 'stream_event':
                continue
            part = event.get('event') or {}
            if part.get('type') == 'message_start':
                mid = (part.get('message') or {}).get('id')
            elif part.get('type') == 'message_delta' and mid:
                usage = part.get('usage') or {}
                seen[mid] = sum(usage.get(k) or 0 for k in (
                    'input_tokens', 'cache_read_input_tokens', 'cache_creation_input_tokens'))
    return list(seen.values())


def main():
    summary_path = HERE / 'results' / 'summary.json'
    if not summary_path.exists():
        raise SystemExit('no results/summary.json: run harness.py reveal first')
    payload = json.loads(summary_path.read_text())
    series, problems = {}, []
    for run in payload['runs']:
        path = RUNS / run['id'] / 'stream.jsonl'
        if not path.exists():
            problems.append('%s has no stream' % run['id'])
            continue
        values = context_series(path)
        series[run['id']] = values
        if (max(values) if values else 0) != run['peak_context'] or len(values) != run['requests']:
            problems.append('%s: series has %d requests and a peak of %s; the score has %s and %s' % (
                run['id'], len(values), max(values) if values else 0, run['requests'], run['peak_context']))
    if problems:
        raise SystemExit('\n'.join(problems))
    metrics = json.loads(METRICS.read_text())
    metrics.setdefault('ablation', {})['context_series'] = series
    METRICS.write_text(json.dumps(metrics, indent=1, sort_keys=True) + '\n')
    print('kept the series of %d runs' % len(series))


if __name__ == '__main__':
    main()
