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
                if self.headers.get('Authorization') == 'Bearer ' + relay.key:
                    status, size = relay.pass_on(self)
                else:
                    self.send_error(401)
                    status, size = 401, 0
                self.close_connection = True
                if relay.log:
                    relay.log.write(json.dumps({
                        't': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
                        'method': self.command, 'path': self.path[:80], 'status': status,
                        'bytes': size, 'seconds': round(time.time() - started, 1)}) + '\n')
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
        h.end_headers()
        size = 0
        try:
            while True:
                chunk = resp.read1(CHUNK)
                if not chunk:
                    break
                h.wfile.write(chunk)
                size += len(chunk)
                h.wfile.flush()
        except OSError:
            pass
        conn.close()
        return resp.status, size

    def env(self):
        return {'ANTHROPIC_BASE_URL': self.url, 'ANTHROPIC_AUTH_TOKEN': self.key}

    def stop(self):
        self.server.shutdown()
        self.server.server_close()
        if self.log:
            self.log.close()
