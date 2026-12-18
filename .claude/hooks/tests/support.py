"""Test support: a fake Zekra server and helpers to run a hook the way an agent does.

Stdlib only, like the hooks. Nothing here talks to a real Zekra, a real home directory or the
real environment: every test gets its own temp HOME and an explicit env dict.
"""
import io
import json
import os
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

HOOKS_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
if HOOKS_DIR not in sys.path:
    sys.path.insert(0, HOOKS_DIR)

import zekra_hooks  # noqa: E402  (after the path tweak)

HOOK_PATH = os.path.join(HOOKS_DIR, "zekra_hooks.py")
SHIM_PATH = os.path.join(HOOKS_DIR, "capture-mode.py")
INSTALL_PATH = os.path.join(HOOKS_DIR, "install.py")


class FakeZekra:
    """Just enough of the brain's REST surface for the hooks. Records every request."""

    def __init__(self):
        self.requests = []
        self.recall_results = []
        self.conflicts = []
        self.models = []          # {name, question, version, sourceCount, pending, content}
        self.status = 200         # anything but 200 is answered to every request
        self.delay = 0.0
        self.httpd = None
        self.thread = None

    # -- lifecycle
    def start(self):
        fake = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.0"

            def log_message(self, *a):
                pass

            def _serve(self, method):
                u = urlparse(self.path)
                n = int(self.headers.get("Content-Length") or 0)
                raw = self.rfile.read(n) if n else b""
                try:
                    body = json.loads(raw.decode("utf-8")) if raw else None
                except ValueError:
                    body = None
                fake.requests.append({"method": method, "path": u.path, "query": {
                    k: v[0] for k, v in parse_qs(u.query).items()}, "body": body,
                    "headers": {k.lower(): v for k, v in self.headers.items()}})
                if fake.delay:
                    time.sleep(fake.delay)
                code, out = fake.answer(method, u.path, parse_qs(u.query), body)
                data = json.dumps(out).encode("utf-8")
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                self._serve("GET")

            def do_POST(self):
                self._serve("POST")

        class Server(ThreadingHTTPServer):
            daemon_threads = True

            def handle_error(self, request, client_address):
                pass  # a client that gave up is not a test failure

        self.httpd = Server(("127.0.0.1", 0), Handler)
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    def stop(self):
        if self.httpd:
            self.httpd.shutdown()
            self.httpd.server_close()
            self.thread.join(5)
            self.httpd = None

    @property
    def url(self):
        return "http://127.0.0.1:%d" % self.httpd.server_address[1]

    # -- routes
    def answer(self, method, path, query, body):
        if self.status != 200:
            return self.status, {"error": {"code": "forced", "message": "forced status"}}
        if path == "/api/brain/recall" and method == "POST":
            out = {"results": self.recall_results[: int((body or {}).get("limit") or 10)]}
            if self.conflicts:
                out["conflicts"] = self.conflicts
            return 200, out
        if path == "/api/brain/retain" and method == "POST":
            return 200, {"id": "mem-1", "decision": "add"}
        if path == "/api/brain/experiences" and method == "POST":
            return 200, {"id": "exp-1", "kind": (body or {}).get("kind"), "decision": "add", "modelsToRefresh": 0}
        if path == "/api/brain/mental-models" and method == "GET":
            name = (query.get("name") or [""])[0]
            if name:
                for m in self.models:
                    if m["name"] == name:
                        return 200, m
                return 404, {"error": {"code": "not_found"}}
            return 200, {"models": [{k: v for k, v in m.items() if k != "content"} for m in self.models]}
        if path == "/api/brain/mental-models/reflect" and method == "POST":
            return 200, {"results": [{"name": (body or {}).get("name", ""), "changed": True}]}
        return 404, {"error": {"code": "not_found"}}

    # -- inspection
    def calls(self, path=None, method=None):
        return [r for r in self.requests
                if (path is None or r["path"] == path) and (method is None or r["method"] == method)]


def mem(mid, content, **kw):
    out = {"id": mid, "content": content, "score": 0.9, "network": "world", "memoryType": "semantic",
           "validAt": "2026-12-01T10:00:00Z"}
    out.update(kw)
    return out


def model(name, content, version=2, source_count=5, pending=0, question="What do we know?"):
    return {"name": name, "question": question, "version": version, "sourceCount": source_count,
            "pending": pending, "content": content}


def hook_env(server, tmp, **extra):
    """A complete, explicit environment: the hooks never see the developer's real one."""
    env = {"HOME": tmp, "PATH": os.environ.get("PATH", ""), "ZEKRA_TOKEN": "tok-test-0123456789",
           "ZEKRA_NAMESPACE": "proj", "ZEKRA_HOOK_STATE_DIR": os.path.join(tmp, "state"),
           "ZEKRA_HOOK_SYNC": "1"}
    if server is not None:
        env["ZEKRA_API_URL"] = server.url
    env.update(extra)
    return env


def run_hook(event, payload, env, agent=None, raw=None):
    """Run one hook in-process, as main() does. Returns (exit code, stdout text, parsed JSON or None)."""
    argv = [event] + (["--agent", agent] if agent else [])
    stdin = io.BytesIO(raw if raw is not None else json.dumps(payload).encode("utf-8"))
    stdout = io.BytesIO()
    rc = zekra_hooks.main(argv, stdin=stdin, stdout=stdout, env=env)
    text = stdout.getvalue().decode("utf-8")
    try:
        return rc, text, json.loads(text) if text.strip() else None
    except ValueError:
        return rc, text, None


def context_of(parsed):
    return parsed["hookSpecificOutput"]["additionalContext"]


def write_transcript(path, records):
    with open(path, "w", encoding="utf-8") as fh:
        for r in records:
            fh.write(json.dumps(r) + "\n")


def asst(text):
    return {"type": "assistant", "message": {"role": "assistant", "content": [{"type": "text", "text": text}]}}


def user(text):
    return {"type": "user", "message": {"role": "user", "content": text}}


def tool_use():
    return {"type": "assistant", "message": {"role": "assistant", "content": [
        {"type": "tool_use", "name": "Bash", "input": {"command": "ls"}}]}}
