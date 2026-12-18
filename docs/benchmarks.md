# Benchmarks: LongMemEval retrieval harness

`scripts/bench/longmemeval.py` measures how well Zekra's recall finds the right conversation
when a question is asked about the past. It runs the **retrieval half** of
[LongMemEval](https://github.com/xiaowu0162/LongMemEval) (Wu et al., MIT licence): the
official `recall_any@k` and `recall_all@k` over the question's answer sessions, plus MRR and
NDCG@10, overall and per question type. Python 3 standard library only, $0 to run.

It is a harness, not a result. No published number comes from it yet (see "What a real run
needs").

## What it does

For each question of a LongMemEval file it

1. creates a throw-away brain `<prefix>-<question_id>` (questions cannot leak into each other),
2. ingests the question's haystack sessions,
3. calls `POST /api/brain/recall` with the question,
4. maps every hit back to the session it came from and scores the ranked session list,
5. deletes the brain (`--keep` to inspect it).

Two ingest modes:

| `--mode` | How a session is stored | How a hit maps back to its session |
|---|---|---|
| `docs` (default) | one verbatim [knowledge-bank](./knowledge-banks.md) document, `ref = session:<id>` | the hit's `citation.ref` |
| `memories` | one memory per turn, content prefixed `[session:<id>]` | the prefix |

Abstention questions (`*_abs`, no answer session) are ingested and recalled but not scored,
as in the official retrieval evaluation.

## Run it

```bash
# unit tests (pure, no server)
(cd scripts/bench && python3 -m unittest -q test_longmemeval)

# the bundled sample: 3 hand-written questions in the LongMemEval shape (not the real data)
python3 scripts/bench/longmemeval.py --data scripts/bench/testdata/sample.json \
    --api http://127.0.0.1:8080 --mode docs --out out.json --emit-context ctx.jsonl
```

A server with auth needs `--token` (or `ZEKRA_TOKEN`). The sample numbers from a dev server
with a stand-in embedder mean nothing: only a server with the real embedding model and
reranker gives a score worth quoting.

## What a real run needs

- **The data.** `longmemeval_s` (about 500 questions, around 50 sessions each) from the
  LongMemEval release; not vendored here. `--limit` defaults to 10 and the script refuses more
  than 50 questions without `--allow-large`, because every question ingests a whole haystack.
- **Compute and time.** A full `_s` run is roughly 25,000 sessions to embed. With the local
  embedding server that is time, not money; with a paid embedding API it is spend. Decide
  before running.
- **Answering and judging are not included.** LongMemEval's headline accuracy needs a reader
  model to answer from the retrieved context and a judge model to grade it. That is the only
  part that costs money. `--emit-context` writes, per question, the sessions recall returned
  and their text as JSONL (`question_id`, `question`, `retrieved_sessions`, `context`), so
  any reader and the official judge can be run on it later.

## Metrics

- `recall_any@k`: 1 when at least one answer session is in the first k distinct sessions.
- `recall_all@k`: 1 when every answer session is.
- `mrr`, `ndcg@10`: over the ranked distinct sessions, binary relevance.
- Sessions are ranked by the first hit that belongs to them.
