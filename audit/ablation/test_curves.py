#!/usr/bin/env python3
"""Test audit/ablation/curves.py on a temporary directory. Usage: python3 -m unittest audit.ablation.test_curves"""
import contextlib
import io
import json
import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

RUNS_ROOT = tempfile.TemporaryDirectory(prefix='ohya-curves-test-')
os.environ['ABLATION_ROOT'] = RUNS_ROOT.name
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import curves  # noqa: E402

STORED = {'ablation': {'status': 'revealed'}}


def tearDownModule():
    RUNS_ROOT.cleanup()


def stream(path, contexts):
    events = []
    for number, context in enumerate(contexts):
        events.append({'type': 'stream_event',
                       'event': {'type': 'message_start', 'message': {'id': 'm%d' % number}}})
        events.append({'type': 'stream_event', 'event': {'type': 'message_delta', 'usage': {
            'input_tokens': context, 'cache_read_input_tokens': 0, 'cache_creation_input_tokens': 0,
            'output_tokens': 1}}})
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(''.join(json.dumps(event) + '\n' for event in events))


class CurvesTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix='ohya-curves-test-'))
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)
        self.runs = self.root / 'runs'
        (self.root / 'results').mkdir()
        self.metrics = self.root / 'metrics.json'
        self.metrics.write_text(json.dumps(STORED))
        for patcher in (mock.patch.object(curves, 'HERE', self.root),
                        mock.patch.object(curves, 'METRICS', self.metrics),
                        mock.patch.object(curves, 'RUNS', self.runs)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def main(self, runs):
        (self.root / 'results' / 'summary.json').write_text(json.dumps({'runs': runs}))
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            try:
                curves.main()
            except SystemExit as stopped:
                return stopped.code, out.getvalue()
        return 0, out.getvalue()

    def stored(self):
        return json.loads(self.metrics.read_text())

    def test_the_series_of_each_run_is_kept(self):
        stream(self.runs / 'run-01' / 'stream.jsonl', [10, 30])
        stream(self.runs / 'run-02' / 'stream.jsonl', [20])
        runs = [{'id': 'run-01', 'requests': 2, 'peak_context': 30},
                {'id': 'run-02', 'requests': 1, 'peak_context': 20}]
        self.assertEqual(self.main(runs), (0, 'kept the series of 2 runs\n'))
        self.assertEqual(self.stored()['ablation']['context_series'], {'run-01': [10, 30], 'run-02': [20]})

    def test_a_run_without_a_stream_stops_the_script_before_it_writes(self):
        stream(self.runs / 'run-01' / 'stream.jsonl', [10])
        runs = [{'id': 'run-01', 'requests': 1, 'peak_context': 10},
                {'id': 'run-02', 'requests': 1, 'peak_context': 5}]
        self.assertEqual(self.main(runs), ('run-02 has no stream', ''))
        self.assertEqual(self.stored(), STORED)

    def test_a_series_that_disagrees_with_the_score_stops_the_script(self):
        stream(self.runs / 'run-01' / 'stream.jsonl', [10, 30])
        runs = [{'id': 'run-01', 'requests': 3, 'peak_context': 25}]
        code, out = self.main(runs)
        self.assertEqual(code, 'run-01: series has 2 requests and a peak of 30; the score has 3 and 25')
        self.assertEqual(out, '')
        self.assertEqual(self.stored(), STORED)

    def test_each_problem_is_reported_in_one_stop(self):
        stream(self.runs / 'run-01' / 'stream.jsonl', [10])
        runs = [{'id': 'run-01', 'requests': 2, 'peak_context': 10}, {'id': 'run-02', 'requests': 1, 'peak_context': 5}]
        self.assertEqual(self.main(runs)[0], 'run-01: series has 1 requests and a peak of 10; the score has 2 and 10\n'
                                               'run-02 has no stream')


if __name__ == '__main__':
    unittest.main()
