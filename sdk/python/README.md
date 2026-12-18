# zekra (Python)

Thin, dependency-free client for the Zekra brain API. Python 3.9+.

```python
from zekra import Zekra, ZekraError

z = Zekra("https://app.zekra.dev", token="cbt_...", agent_id="my-agent")
z.retain("research", "Competitor X raised prices 20% in March.", source_kind="manual")
hits = z.recall("research", "competitor pricing", limit=5)["results"]

z.ingest_document("research", open("policy.md").read(), ref="policy/pricing", authority="primary")
z.record_experience("research", "tool_failure", "deploy", "deploy failed: lock timeout", lesson="run migrations first")
z.define_mental_model("research", "deploy-playbook", "How should I deploy?", subjects=["deploy"])
z.reflect("research", "deploy-playbook")
```

Keyword arguments are the API's fields in snake_case (`source_kind` → `sourceKind`). `Zekra.request(method, path, body, query)` reaches any endpoint without a method. Errors raise `ZekraError` with `.status` and `.code`. See `docs/sdk.md` and `docs/api.md`.
