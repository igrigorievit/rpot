#!/usr/bin/env python3
"""Тестовый upstream для e2e: фикс-ответы на /v2/* и счётчик вызовов /count.

Запуск: python3 scripts/mock_upstream.py [port]   (по умолчанию 8000)
"""
import http.server
import json
import sys
import threading

count = 0
lock = threading.Lock()


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_GET(self):
        global count
        if self.path == "/count":
            with lock:
                n = count  # сам /count в счётчик не входит
            body = json.dumps({"count": n}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path.startswith("/v2/"):
            with lock:
                count += 1
            body = b'{"version":"3.21.12.872","caption":"mock","date":20261222}'
            self.send_response(200)
            self.send_header("Content-Type", "application/json;charset=utf-8")
            self.send_header("Access-Control-Allow-Origin", "*")
            self.send_header("Set-Cookie", "session-cookie=mock; Path=/; HttpOnly")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, fmt, *args):
        sys.stderr.write("MOCK %s %s\n" % (self.command, self.path))
        sys.stderr.flush()


if __name__ == "__main__":
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 8000
    print(f"mock upstream on :{port}", flush=True)
    http.server.ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()
