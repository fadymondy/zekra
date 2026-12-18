import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

from zekra import Zekra, ZekraError


class Handler(BaseHTTPRequestHandler):
    seen = []
    reply = (200, {"ok": True})

    def _go(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n)) if n else None
        Handler.seen.append({"method": self.command, "path": self.path, "body": body, "headers": dict(self.headers)})
        status, payload = Handler.reply
        raw = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    do_GET = do_POST = do_PATCH = do_DELETE = _go

    def log_message(self, *a):
        pass


class ClientTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.srv = HTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.z = Zekra(f"http://127.0.0.1:{cls.srv.server_port}/", token="cbt_x", agent_id="agent-1")

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def setUp(self):
        Handler.seen, Handler.reply = [], (200, {"ok": True})

    def last(self):
        return Handler.seen[-1]

    def test_retain_sends_camel_case_and_headers(self):
        self.z.retain("research", "hello", source_kind="manual", importance_hint=0.7, metadata=None)
        r = self.last()
        self.assertEqual((r["method"], r["path"]), ("POST", "/api/brain/retain"))
        self.assertEqual(r["body"], {"namespace": "research", "content": "hello", "sourceKind": "manual", "importanceHint": 0.7})
        self.assertEqual(r["headers"]["X-Zekra-Token"], "cbt_x")
        self.assertEqual(r["headers"]["X-Agent-Id"], "agent-1")
        self.assertEqual(r["headers"]["Content-Type"], "application/json")

    def test_recall_drops_none_and_keeps_limit(self):
        self.z.recall("r", "q", limit=3, as_of="2026-01-01T00:00:00Z", types=["fact"])
        self.assertEqual(self.last()["body"], {"namespace": "r", "query": "q", "limit": 3, "asOf": "2026-01-01T00:00:00Z", "types": ["fact"]})

    def test_get_with_query_string(self):
        self.z.get_memory("r", "id 1")
        self.assertEqual(self.last()["path"], "/api/brain/memory?namespace=r&id=id+1")
        self.z.list_experiences("r", kinds=["tool_failure", "task_failure"], limit=5)
        self.assertEqual(self.last()["path"], "/api/brain/experiences?namespace=r&kind=tool_failure%2Ctask_failure&limit=5")

    def test_documents(self):
        self.z.ingest_document("r", "text", ref="a/b", authority="primary")
        self.assertEqual(self.last()["body"], {"namespace": "r", "text": "text", "ref": "a/b", "authority": "primary"})
        self.z.get_document("abc", text=True)
        self.assertEqual(self.last()["path"], "/api/brain/documents/abc?text=1")
        self.z.update_document("abc", title="T")
        self.assertEqual((self.last()["method"], self.last()["body"]), ("PATCH", {"title": "T"}))
        self.z.delete_document("abc")
        self.assertEqual(self.last()["method"], "DELETE")

    def test_learning(self):
        self.z.record_experience("r", "tool_failure", "deploy", "failed", lesson="x", evidence={"code": "55P03"})
        self.assertEqual(self.last()["path"], "/api/brain/experiences")
        self.assertEqual(self.last()["body"]["evidence"], {"code": "55P03"})
        self.z.define_mental_model("r", "m", "q?", subjects=["deploy"])
        self.assertEqual(self.last()["body"], {"namespace": "r", "name": "m", "question": "q?", "subjects": ["deploy"]})
        self.z.reflect("r")
        self.assertEqual(self.last()["body"], {"namespace": "r"})
        self.z.mental_model("r", "m")
        self.assertEqual(self.last()["path"], "/api/brain/mental-models?namespace=r&name=m")

    def test_delete_brain_confirms_with_the_name(self):
        self.z.delete_brain("tmp")
        self.assertEqual(self.last()["body"], {"namespace": "tmp", "confirm": "tmp"})

    def test_error_shape(self):
        Handler.reply = (403, {"error": {"code": "permission_denied", "message": "no write access to brain r"}})
        with self.assertRaises(ZekraError) as cm:
            self.z.retain("r", "x")
        e = cm.exception
        self.assertEqual((e.status, e.code, e.message), (403, "permission_denied", "no write access to brain r"))
        self.assertTrue(e.is_permission_denied)
        Handler.reply = (404, {"error": {"code": "not_found", "message": "gone"}})
        with self.assertRaises(ZekraError) as cm:
            self.z.get_memory("r", "x")
        self.assertTrue(cm.exception.is_not_found)

    def test_non_json_error_body(self):
        err = Zekra._error(502, b"<html>bad gateway</html>")
        self.assertEqual((err.status, err.code), (502, "error"))
        self.assertIn("bad gateway", err.message)

    def test_no_token_no_header(self):
        z = Zekra(f"http://127.0.0.1:{self.srv.server_port}")
        z.ping()
        self.assertNotIn("X-Zekra-Token", self.last()["headers"])

    def test_requires_base_url(self):
        with self.assertRaises(ValueError):
            Zekra("")


if __name__ == "__main__":
    unittest.main()
