#!/usr/bin/env python3
"""Test the relay of audit/ablation/endpoint.py on 127.0.0.1. Usage: python3 -m unittest audit.ablation.test_endpoint"""
import http.client
import json
import os
import re
import shutil
import socket
import struct
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

RUNS_ROOT = tempfile.TemporaryDirectory(prefix='ohya-endpoint-test-')
os.environ['ABLATION_ROOT'] = RUNS_ROOT.name
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import blind  # noqa: E402
import endpoint  # noqa: E402
import harness  # noqa: E402

BODY = b'e' * 53
COMPLETE = b'HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: 53\r\n\r\n' + BODY
CUT = b'HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n' + BODY
CHUNKED_HEAD = b'HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n'
CUT_CHUNKED = CHUNKED_HEAD + b'35\r\n' + BODY + b'\r\n'
FIRST_CHUNK = b'5\r\n' + b'e' * 5 + b'\r\n'
LAST_CHUNK = b'30\r\n' + b'e' * 48 + b'\r\n0\r\n\r\n'


class Upstream:
    def __init__(self, parts, ending, gate=None):
        self.gate = gate
        self.got = threading.Event()
        self.socket = socket.socket()
        self.socket.bind(('127.0.0.1', 0))
        self.socket.listen(1)
        self.port = self.socket.getsockname()[1]
        threading.Thread(target=self.serve, args=(parts, ending), daemon=True).start()

    def serve(self, parts, ending):
        conn, _ = self.socket.accept()
        self.socket.close()
        data = b''
        while b'\r\n\r\n' not in data:
            data += conn.recv(65536)
        head, _, body = data.partition(b'\r\n\r\n')
        length = int(re.search(rb'(?i)\ncontent-length:\s*(\d+)', head).group(1))
        while len(body) < length:
            body += conn.recv(65536)
        self.got.set()
        for n, part in enumerate(parts):
            if n and self.gate:
                self.gate.wait(10)
            conn.sendall(part)
        if ending == 'reset':
            time.sleep(0.3)
            conn.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack('ii', 1, 0))
        conn.close()


class Client:
    def __init__(self, port, key):
        self.socket = socket.create_connection(('127.0.0.1', port), timeout=10)
        request = 'POST /v1/messages HTTP/1.1\r\nHost: relay\r\nAuthorization: Bearer %s\r\nContent-Length: 0\r\n\r\n'
        self.socket.sendall((request % key).encode())

    def reads_until(self, mark):
        data = b''
        while mark not in data:
            data += self.socket.recv(65536)
        return data

    def leaves(self):
        self.socket.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack('ii', 1, 0))
        self.socket.close()


def tearDownModule():
    RUNS_ROOT.cleanup()


class RelayTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix='ohya-relay-test-'))
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)
        self.run = self.root / 'run-01'
        (self.run / 'logs').mkdir(parents=True)

    def relay(self, upstream):
        relay = endpoint.Relay('http://127.0.0.1:%d' % upstream.port, {'Authorization': 'Bearer upstream'},
                               log=self.run / 'logs' / 'relay.jsonl')
        self.addCleanup(relay.stop)
        return relay

    def answer(self, parts, ending):
        upstream = Upstream(parts, ending)
        relay = self.relay(upstream)
        client = http.client.HTTPConnection('127.0.0.1', relay.server.server_address[1], timeout=10)
        client.request('POST', '/v1/messages', body=b'{}',
                       headers={'Authorization': 'Bearer ' + relay.key, 'Content-Type': 'application/json'})
        client.getresponse().read()
        client.close()

    def client_leaves(self, parts, before_leave):
        gate = threading.Event()
        upstream = Upstream(parts, 'close', gate)
        relay = self.relay(upstream)
        client = Client(relay.server.server_address[1], relay.key)
        self.assertTrue(upstream.got.wait(10))
        before_leave(client)
        client.leaves()
        gate.set()

    def rows(self):
        path = self.run / 'logs' / 'relay.jsonl'
        for _ in range(50):
            rows = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
            if rows:
                return rows
            time.sleep(0.1)
        return []

    def check_cut_answer(self, parts, ending):
        self.answer(parts, ending)
        rows = self.rows()
        self.assertEqual(len(rows), 1)
        self.assertTrue(rows[0].get('error'), rows)
        self.assertEqual((rows[0]['status'], rows[0]['bytes']), (None, None))
        self.assertEqual(harness.relay_stats(self.run), (1, 1, 0))
        self.assertEqual(blind.relay(self.run)[1], 1)
        launch = {'relay_bad': 1, 'rc': 0, 'timed_out': False}
        self.assertEqual(harness.session_fault(launch, {'api_error': False}), 'relay_error')

    def check_client_left(self, delivered):
        rows = self.rows()
        self.assertEqual(len(rows), 1)
        self.assertNotIn('error', rows[0])
        self.assertEqual((rows[0]['status'], rows[0]['bytes']), (200, delivered))
        self.assertEqual(harness.relay_stats(self.run), (1, 0, 0))
        at_limit = {'relay_bad': 0, 'rc': -15, 'timed_out': True}
        self.assertEqual(harness.session_fault(at_limit, {'api_error': False}), None)

    def test_an_upstream_that_resets_the_answer_is_an_error(self):
        self.check_cut_answer((CUT,), 'reset')

    def test_an_upstream_that_cuts_a_chunked_answer_is_an_error(self):
        self.check_cut_answer((CUT_CHUNKED,), 'close')

    def test_a_complete_answer_is_not_an_error(self):
        self.answer((COMPLETE,), 'close')
        rows = self.rows()
        self.assertEqual(len(rows), 1)
        self.assertNotIn('error', rows[0])
        self.assertEqual((rows[0]['status'], rows[0]['bytes']), (200, len(BODY)))
        self.assertEqual(harness.relay_stats(self.run), (1, 0, 0))

    def test_a_client_that_leaves_before_the_headers_is_not_an_error(self):
        self.client_leaves((COMPLETE,), lambda client: None)
        self.check_client_left(0)

    def test_a_client_that_leaves_in_the_answer_is_not_an_error(self):
        self.client_leaves((CHUNKED_HEAD + FIRST_CHUNK, LAST_CHUNK),
                           lambda client: client.reads_until(b'e' * 5))
        self.check_client_left(5)


class RelayBadTest(unittest.TestCase):
    def test_each_counted_kind(self):
        rows = [{'status': 200}, {'status': 429}, {'status': 401}, {'status': 502},
                {'status': None, 'error': 'ConnectionResetError: reset'}]
        self.assertEqual(endpoint.relay_bad(rows), 3)
        self.assertEqual(endpoint.relay_rate_limited(rows), 1)

    def test_a_retried_rate_limit_is_no_fault(self):
        rows = [{'status': 429}, {'status': 429}, {'status': 200}]
        self.assertEqual(endpoint.relay_bad(rows), 0)
        launch = {'relay_bad': 0, 'rc': 0, 'timed_out': False}
        self.assertIsNone(harness.session_fault(launch, {'api_error': False}))


if __name__ == '__main__':
    unittest.main()
