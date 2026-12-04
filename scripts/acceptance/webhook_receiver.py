#!/usr/bin/env python3
"""Acceptance webhook receiver: logs every POST /hook (timestamp/auth header/body) to a JSONL file."""
import json
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

LOG = sys.argv[2] if len(sys.argv) > 2 else ".acceptance/logs/webhooks.jsonl"
EXPECT_SECRET = sys.argv[1] if len(sys.argv) > 1 else ""
# Default port 9700 (notify precedent); parallel domains like server-backup pass argv[3] to stagger
PORT = int(sys.argv[3]) if len(sys.argv) > 3 else 9700


class Hook(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(length).decode("utf-8", "replace")
        secret = self.headers.get("X-Cockpit-Secret", "")
        ok = (not EXPECT_SECRET) or secret == EXPECT_SECRET
        with open(LOG, "a") as f:
            f.write(json.dumps({
                "ts": self.date_time_string(),
                "path": self.path,
                "secret_ok": ok,
                "body": body,
            }) + "\n")
        self.send_response(200 if ok else 401)
        self.end_headers()
        self.wfile.write(b"ok")

    def log_message(self, *args):
        pass


HTTPServer(("127.0.0.1", PORT), Hook).serve_forever()
