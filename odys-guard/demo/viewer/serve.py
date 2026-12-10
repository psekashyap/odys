#!/usr/bin/env python3
"""Serve the take viewer live (docs/DEMO.md, "The product video").

    demo/viewer/serve.py --take DIR [--port 8765] [--host 127.0.0.1]

Serves demo/viewer/ and, at /events, a Server-Sent Events stream of the take: every line of
DIR/transcript.jsonl and DIR/capture.jsonl, first what is already there, then each new line as the take
writes it (complete lines only). meta.json, once it exists, is sent as an event named "meta". Open
http://127.0.0.1:8765/ while demo/video/take.sh runs. Standard library only; it binds to the loopback
address unless --host says otherwise.
"""
import argparse
import json
import os
import sys
import time
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
STREAMS = ("transcript.jsonl", "capture.jsonl")
POLL = 0.2
KEEPALIVE = 10.0


class Tail:
    """Complete lines appended to one file since the last read; a file that does not exist yet is empty."""

    def __init__(self, path):
        self.path, self.offset, self.buf = path, 0, b""

    def lines(self):
        try:
            size = os.path.getsize(self.path)
        except OSError:
            return []
        if size < self.offset:  # replaced or truncated: start again
            self.offset, self.buf = 0, b""
        if size == self.offset:
            return []
        with open(self.path, "rb") as f:
            f.seek(self.offset)
            data = f.read(size - self.offset)
        self.offset += len(data)
        self.buf += data
        *done, self.buf = self.buf.split(b"\n")
        out = []
        for raw in done:
            raw = raw.strip()
            if not raw:
                continue
            try:
                json.loads(raw)
            except ValueError:
                continue
            out.append(raw.decode("utf-8", "replace"))
        return out


def make_handler(take):
    class Handler(SimpleHTTPRequestHandler):
        def __init__(self, *a, **kw):
            super().__init__(*a, directory=HERE, **kw)

        def log_message(self, fmt, *args):  # quiet: one line per request is noise during a take
            pass

        def end_headers(self):
            self.send_header("Cache-Control", "no-store")
            super().end_headers()

        def do_GET(self):
            path = self.path.split("?", 1)[0]
            if path == "/events":
                return self.events()
            if path not in ("/", "/index.html", "/viewer.css", "/viewer.js"):
                self.send_error(404)
                return
            return super().do_GET()

        def events(self):
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream; charset=utf-8")
            self.send_header("Connection", "keep-alive")
            self.end_headers()
            tails = [Tail(os.path.join(take, n)) for n in STREAMS]
            meta_path, meta_sent = os.path.join(take, "meta.json"), None
            last = time.monotonic()
            try:
                while True:
                    out = []
                    for t in tails:
                        out += [f"data: {line}\n\n" for line in t.lines()]
                    try:
                        mtime = os.path.getmtime(meta_path)
                    except OSError:
                        mtime = None
                    if mtime is not None and mtime != meta_sent:
                        try:
                            meta = json.dumps(json.load(open(meta_path, encoding="utf-8")))
                            out.append(f"event: meta\ndata: {meta}\n\n")
                            meta_sent = mtime
                        except (OSError, ValueError):
                            pass  # being written; next round
                    if not out and time.monotonic() - last > KEEPALIVE:
                        out.append(": keep-alive\n\n")
                    if out:
                        self.wfile.write("".join(out).encode("utf-8"))
                        self.wfile.flush()
                        last = time.monotonic()
                    time.sleep(POLL)
            except (BrokenPipeError, ConnectionResetError):
                return

    return Handler


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("--take", required=True, help="take directory (transcript.jsonl, capture.jsonl)")
    ap.add_argument("--port", type=int, default=8765)
    ap.add_argument("--host", default="127.0.0.1")
    args = ap.parse_args()
    take = os.path.abspath(args.take)
    if not os.path.isdir(take):
        sys.exit(f"serve.py: no take directory {take}")
    server = ThreadingHTTPServer((args.host, args.port), make_handler(take))
    server.daemon_threads = True
    print(f"viewer: http://{args.host}:{server.server_address[1]}/  (take {take})", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
