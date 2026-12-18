import json, os, unittest
import longmemeval as L

HERE = os.path.dirname(os.path.abspath(__file__))


class Pure(unittest.TestCase):
    def test_ranked_sessions_dedupes_in_order(self):
        hits = [{"s": "a"}, {"s": "b"}, {"s": "a"}, {"s": None}, {"s": "c"}]
        self.assertEqual(L.ranked_sessions(hits, lambda h: h["s"]), ["a", "b", "c"])

    def test_metrics(self):
        m = L.metrics_for(["x", "b", "a", "y"], ["a", "b"], [1, 2, 3, 5])
        self.assertEqual((m["recall_any@1"], m["recall_any@2"]), (0.0, 1.0))
        self.assertEqual((m["recall_all@2"], m["recall_all@3"]), (0.0, 1.0))
        self.assertEqual(m["first_rank"], 2)
        self.assertAlmostEqual(m["mrr"], 0.5)
        self.assertGreater(m["ndcg@10"], 0.0)
        self.assertLess(m["ndcg@10"], 1.0)

    def test_metrics_miss(self):
        m = L.metrics_for(["x", "y"], ["a"], [5])
        self.assertEqual((m["recall_any@5"], m["first_rank"], m["mrr"], m["ndcg@10"]), (0.0, 0, 0.0, 0.0))

    def test_perfect_ndcg(self):
        self.assertAlmostEqual(L.metrics_for(["a", "b", "z"], ["a", "b"], [3])["ndcg@10"], 1.0)

    def test_aggregate_by_type(self):
        rows = [{"type": "t1", "metrics": L.metrics_for(["a"], ["a"], [1])},
                {"type": "t1", "metrics": L.metrics_for(["z"], ["a"], [1])},
                {"type": "t2", "metrics": L.metrics_for(["a"], ["a"], [1])}]
        a = L.aggregate(rows)
        self.assertEqual(a["overall"]["n"], 3)
        self.assertEqual(a["by_type"]["t1"]["recall_any@1"], 0.5)
        self.assertEqual(a["by_type"]["t2"]["recall_any@1"], 1.0)
        self.assertEqual(L.aggregate([])["overall"]["n"], 0)

    def test_abstention(self):
        self.assertTrue(L.is_abstention({"question_id": "q_abs", "answer_session_ids": ["a"]}))
        self.assertTrue(L.is_abstention({"question_id": "q", "answer_session_ids": []}))
        self.assertFalse(L.is_abstention({"question_id": "q", "answer_session_ids": ["a"]}))

    def test_extractors(self):
        self.assertEqual(L.session_from_memory({"content": "[session:a1] user: hi"}), "a1")
        self.assertIsNone(L.session_from_memory({"content": "user: hi"}))
        self.assertEqual(L.session_from_citation({"citation": {"ref": "session:b2"}}), "b2")
        self.assertIsNone(L.session_from_citation({"citation": {"ref": "wiki/x"}}))
        self.assertIsNone(L.session_from_citation({}))

    def test_session_text_is_verbatim(self):
        s = [{"role": "user", "content": "A  b\tc"}, {"role": "assistant", "content": "x"}]
        self.assertEqual(L.session_text(s), "user: A  b\tc\nassistant: x")
        self.assertTrue(L.session_text(s, "2026/10/01").startswith("[session date: 2026/10/01]\n"))

    def test_ns_is_safe(self):
        self.assertEqual(L.ns_for("lme", "Q_1.A"), "lme-q-1-a")
        self.assertLessEqual(len(L.ns_for("lme", "x" * 200)), 60)

    def test_sample_file_shape(self):
        with open(os.path.join(HERE, "testdata", "sample.json"), encoding="utf8") as f:
            data = json.load(f)
        self.assertEqual(len(data), 3)
        for e in data:
            self.assertEqual(len(e["haystack_session_ids"]), len(e["haystack_sessions"]))
            for a in e["answer_session_ids"]:
                self.assertIn(a, e["haystack_session_ids"])
        self.assertTrue(L.is_abstention(data[2]))

    def test_large_run_needs_a_flag(self):
        class A: pass
        a = A(); a.data = os.path.join(HERE, "testdata", "sample.json"); a.types = None
        a.limit = 1000; a.allow_large = False; a.k = "5"; a.mode = "docs"; a.token = None
        a.api = "http://127.0.0.1:1"; a.prefix = "x"; a.keep = False; a.out = None; a.emit_context = None
        # the sample has 3 questions, under the cap: no exit. A fake cap proves the guard exists.
        old, L.HARD_CAP = L.HARD_CAP, 2
        try:
            with self.assertRaises(SystemExit):
                L.run(a)
        finally:
            L.HARD_CAP = old


if __name__ == "__main__":
    unittest.main()
