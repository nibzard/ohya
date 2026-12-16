import http.client
import json
import secrets
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

DROP_REQUEST = ('connection', 'keep-alive', 'proxy-authenticate', 'proxy-authorization', 'te',
                'trailer', 'transfer-encoding', 'upgrade', 'expect', 'host', 'content-length',
                'authorization', 'x-api-key')
DROP_RESPONSE = ('connection', 'keep-alive', 'transfer-encoding', 'content-length', 'te',
                 'trailer', 'upgrade', 'proxy-authenticate', 'proxy-authorization')
CHUNK = 65536


class Relay:
    def __init__(self, base_url, auth, log=None):
        up = urllib.parse.urlsplit(base_url)
        self.prefix = up.path.rstrip('/')
        self.key = secrets.token_urlsafe(32)
        self.auth = dict(auth)
        self.conn_cls = http.client.HTTPSConnection if up.scheme == 'https' else http.client.HTTPConnection
        self.conn_args = (up.hostname, up.port)
        self.log = open(log, 'a') if log else None
        relay = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'

            def log_message(self, *args):
                pass

            def do_GET(self):
                self.forward()

            def do_POST(self):
                self.forward()

            def forward(self):
                started = time.time()
                error = None
                if self.headers.get('Authorization') == 'Bearer ' + relay.key:
                    try:
                        status, size = relay.pass_on(self)
                    except (OSError, http.client.HTTPException) as exc:
                        status, size = None, None
                        error = '%s: %s' % (type(exc).__name__, exc)
                else:
                    self.send_error(401)
                    status, size = 401, 0
                self.close_connection = True
                if relay.log:
                    row = {
                        't': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
                        'method': self.command, 'path': self.path[:80], 'status': status,
                        'bytes': size, 'seconds': round(time.time() - started, 1)}
                    if error:
                        row['error'] = error
                    relay.log.write(json.dumps(row) + '\n')
                    relay.log.flush()

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.server.daemon_threads = True
        self.url = 'http://127.0.0.1:%d' % self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    def read_body(self, h):
        if (h.headers.get('Transfer-Encoding') or '').lower() == 'chunked':
            parts = []
            while True:
                size = int(h.rfile.readline().split(b';')[0].strip() or b'0', 16)
                if not size:
                    h.rfile.readline()
                    return b''.join(parts)
                parts.append(h.rfile.read(size))
                h.rfile.readline()
        length = int(h.headers.get('Content-Length') or 0)
        return h.rfile.read(length) if length else None

    def pass_on(self, h):
        body = self.read_body(h)
        headers = {k: v for k, v in h.headers.items() if k.lower() not in DROP_REQUEST}
        headers.update(self.auth)
        conn = self.conn_cls(*self.conn_args, timeout=900)
        try:
            conn.request(h.command, self.prefix + h.path, body=body, headers=headers)
            resp = conn.getresponse()
        except OSError:
            conn.close()
            h.send_error(502)
            return 502, 0
        h.send_response(resp.status)
        for k, v in resp.getheaders():
            if k.lower() not in DROP_RESPONSE:
                h.send_header(k, v)
        h.send_header('Connection', 'close')
        size = 0
        try:
            if self.delivers(h, h.end_headers):
                while True:
                    chunk = resp.read1(CHUNK)
                    if not chunk:
                        break
                    if not self.delivers(h, h.wfile.write, chunk):
                        break
                    size += len(chunk)
        finally:
            conn.close()
        return resp.status, size

    @staticmethod
    def delivers(h, write, *args):
        try:
            write(*args)
        except OSError:
            return False
        return True

    def env(self):
        return {'ANTHROPIC_BASE_URL': self.url, 'ANTHROPIC_AUTH_TOKEN': self.key}

    def stop(self):
        self.server.shutdown()
        self.server.server_close()
        if self.log:
            self.log.close()


RATE_LIMITED = 429


def relay_bad(rows):
    return sum(1 for row in rows if row.get('error') or not 200 <= row['status'] < 300 and row['status'] != RATE_LIMITED)


def relay_rate_limited(rows):
    return sum(1 for row in rows if not row.get('error') and row['status'] == RATE_LIMITED)
