#!/usr/bin/env python3
"""LongMemEval retrieval harness for Zekra (Hindsight gap P3).

Measures the part of LongMemEval (https://github.com/xiaowu0162/LongMemEval, MIT) that
Zekra owns: given a question and a haystack of chat sessions, does recall bring back the
session(s) that hold the answer? It reports recall_any@k and recall_all@k over the
question's answer sessions (the official retrieval metrics), per question type.

What it does NOT do, on purpose: answer the question with a language model or judge the
answer. That is the only part that costs money. `--emit-context` writes what recall
returned for each question as JSONL, so any reader model and the official judge can be run
on it later, by someone who decides to spend.

Python 3 standard library only. Every question gets its own throw-away brain
(`<prefix>-<question_id>`), deleted afterwards, so questions cannot leak into each other.

  python3 scripts/bench/longmemeval.py --data scripts/bench/testdata/sample.json \
      --api http://127.0.0.1:8080 --limit 3

See docs/benchmarks.md.
"""
import argparse
import json
import math
import os
import re
import sys
import time
import urllib.error
import urllib.request

HARD_CAP = 50  # questions per run unless --allow-large: this harness is for samples


# ---------------------------------------------------------------- pure parts (unit-tested)

def session_text(session, date=None):
    """The verbatim text of one chat session: one line per turn."""
    head = f"[session date: {date}]\n" if date else ""
    return head + "\n".join(f"{t.get('role', '?')}: {t.get('content', '')}" for t in session)


def ranked_sessions(hits, extract):
    """Distinct session ids in the order recall returned them (first hit of a session wins)."""
    seen, out = set(), []
    for h in hits:
        sid = extract(h)
        if sid and sid not in seen:
            seen.add(sid)
            out.append(sid)
    return out


def metrics_for(ranked, answer_ids, ks):
    """recall_any@k / recall_all@k and the rank of the first answer session (1-based, 0 = none)."""
    ans = set(answer_ids)
    out = {}
    for k in ks:
        top = set(ranked[:k])
        out[f"recall_any@{k}"] = 1.0 if ans & top else 0.0
        out[f"recall_all@{k}"] = 1.0 if ans and ans <= top else 0.0
    first = next((i + 1 for i, s in enumerate(ranked) if s in ans), 0)
    out["first_rank"] = first
    out["mrr"] = 1.0 / first if first else 0.0
    # NDCG@10 over session ids, binary relevance
    dcg = sum(1.0 / math.log2(i + 2) for i, s in enumerate(ranked[:10]) if s in ans)
    ideal = sum(1.0 / math.log2(i + 2) for i in range(min(len(ans), 10)))
    out["ndcg@10"] = dcg / ideal if ideal else 0.0
    return out


def aggregate(rows):
    """Mean of every metric, overall and per question type. rows: [{type, metrics}]."""
    def mean(rs):
        keys = [k for k in rs[0]["metrics"] if k != "first_rank"]
        return {k: round(sum(r["metrics"][k] for r in rs) / len(rs), 4) for k in keys} | {"n": len(rs)}
    if not rows:
        return {"overall": {"n": 0}, "by_type": {}}
    by = {}
    for r in rows:
        by.setdefault(r["type"], []).append(r)
    return {"overall": mean(rows), "by_type": {t: mean(rs) for t, rs in sorted(by.items())}}


def is_abstention(entry):
    """Abstention questions have no answer session; the official retrieval metrics skip them."""
    return str(entry.get("question_id", "")).endswith("_abs") or not entry.get("answer_session_ids")


_MARK = re.compile(r"^\[session:([^\]\s]+)\]")


def session_from_memory(hit):
    m = _MARK.match(hit.get("content", "") or "")
    return m.group(1) if m else None


def session_from_citation(hit):
    ref = (hit.get("citation") or {}).get("ref", "")
    return ref[len("session:"):] if ref.startswith("session:") else None


# ---------------------------------------------------------------- the API

class Api:
    def __init__(self, base, token=None, agent="longmemeval-bench"):
        self.base, self.token, self.agent = base.rstrip("/"), token, agent

    def post(self, path, body, timeout=120):
        req = urllib.request.Request(self.base + path, data=json.dumps(body).encode(), method="POST")
        req.add_header("content-type", "application/json")
        req.add_header("X-Agent-Id", self.agent)
        if self.token:
            req.add_header("X-Zekra-Token", self.token)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as r:
                return json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            raise RuntimeError(f"{path}: HTTP {e.code} {e.read()[:300].decode('utf8', 'replace')}")


def ns_for(prefix, qid):
    return re.sub(r"[^a-z0-9-]", "-", f"{prefix}-{qid}".lower())[:60]


def ingest(api, ns, entry, mode):
    sessions, ids, dates = entry["haystack_sessions"], entry["haystack_session_ids"], entry.get("haystack_dates") or []
    n = 0
    for i, (sid, sess) in enumerate(zip(ids, sessions)):
        date = dates[i] if i < len(dates) else None
        if mode == "docs":  # verbatim knowledge-bank document, cited on recall (P4)
            api.post("/api/brain/documents", {"namespace": ns, "ref": f"session:{sid}", "title": f"session {sid}",
                                              "text": session_text(sess, date), "authority": "secondary"})
            n += 1
        else:  # one memory per turn, tagged with its session so a hit can be mapped back
            for t in sess:
                if not (t.get("content") or "").strip():
                    continue
                api.post("/api/brain/retain", {"namespace": ns, "content": f"[session:{sid}] {t.get('role', '?')}: {t['content']}",
                                               "sourceKind": "chat", "visibility": "private"})
                n += 1
    return n


def recall(api, ns, question, limit):
    return api.post("/api/brain/recall", {"namespace": ns, "query": question, "limit": limit}).get("results", [])


def run(args):
    with open(args.data, encoding="utf8") as f:
        data = json.load(f)
    if args.types:
        data = [e for e in data if e.get("question_type") in args.types]
    data = data[: args.limit]
    if len(data) > HARD_CAP and not args.allow_large:
        sys.exit(f"{len(data)} questions is more than a sample ({HARD_CAP}). Each one ingests a whole haystack; pass --allow-large to go on.")
    ks = sorted({int(k) for k in args.k.split(",")})
    limit = max(ks + [10]) * (3 if args.mode == "memories" else 1)  # turns of one session repeat: look deeper
    api = Api(args.api, args.token or os.environ.get("ZEKRA_TOKEN"))
    extract = session_from_citation if args.mode == "docs" else session_from_memory
    rows, skipped, ctx = [], 0, open(args.emit_context, "w", encoding="utf8") if args.emit_context else None
    for i, e in enumerate(data, 1):
        qid, ns = e["question_id"], ns_for(args.prefix, e["question_id"])
        t0 = time.time()
        try:
            n = ingest(api, ns, e, args.mode)
            t1 = time.time()
            hits = recall(api, ns, e["question"], limit)
            t2 = time.time()
        finally:
            if not args.keep:
                try:
                    api.post("/api/brain/brain/delete", {"namespace": ns, "confirm": ns})
                except RuntimeError as err:
                    print(f"  cleanup of {ns} failed: {err}", file=sys.stderr)
        ranked = ranked_sessions(hits, extract)
        if ctx:
            ctx.write(json.dumps({"question_id": qid, "question": e["question"], "question_date": e.get("question_date"),
                                  "retrieved_sessions": ranked[: max(ks)],
                                  "context": [h.get("content") for h in hits[: max(ks) * 2]]}, ensure_ascii=False) + "\n")
        if is_abstention(e):
            skipped += 1
            print(f"[{i}/{len(data)}] {qid}: abstention, retrieval not scored")
            continue
        m = metrics_for(ranked, e["answer_session_ids"], ks)
        rows.append({"id": qid, "type": e.get("question_type", "?"), "metrics": m, "ingested": n,
                     "ingest_s": round(t1 - t0, 2), "recall_s": round(t2 - t1, 3)})
        print(f"[{i}/{len(data)}] {qid} ({e.get('question_type')}): first_rank={m['first_rank']} "
              + " ".join(f"any@{k}={int(m[f'recall_any@{k}'])}" for k in ks))
    if ctx:
        ctx.close()
    agg = aggregate(rows)
    out = {"mode": args.mode, "api": args.api, "k": ks, "scored": len(rows), "abstention_skipped": skipped,
           "summary": agg, "questions": rows,
           "note": "retrieval only: no answer generation and no judge (see docs/benchmarks.md)"}
    if args.out:
        with open(args.out, "w", encoding="utf8") as f:
            json.dump(out, f, indent=2, ensure_ascii=False)
    print(json.dumps(agg, indent=2))
    return out


def main(argv=None):
    p = argparse.ArgumentParser(description="LongMemEval retrieval harness for Zekra")
    p.add_argument("--data", required=True, help="LongMemEval JSON (longmemeval_s/m/oracle, or the bundled sample)")
    p.add_argument("--api", default=os.environ.get("ZEKRA_API_URL", "http://127.0.0.1:8080"))
    p.add_argument("--token", help="access token, sent as X-Zekra-Token (or ZEKRA_TOKEN); omit on a dev server without auth")
    p.add_argument("--mode", choices=["docs", "memories"], default="docs",
                   help="docs: each session is a verbatim knowledge-bank document, hits are cited; memories: one memory per turn")
    p.add_argument("--limit", type=int, default=10, help="questions to run (default 10)")
    p.add_argument("--types", nargs="*", help="only these question_type values")
    p.add_argument("--k", default="1,3,5,10", help="comma list of cut-offs")
    p.add_argument("--prefix", default="lme", help="brain name prefix; every question gets its own brain")
    p.add_argument("--keep", action="store_true", help="keep the per-question brains (default: delete them)")
    p.add_argument("--allow-large", action="store_true")
    p.add_argument("--out", help="write the full result JSON here")
    p.add_argument("--emit-context", help="write retrieved context per question as JSONL for a later reader/judge")
    run(p.parse_args(argv))


if __name__ == "__main__":
    main()
