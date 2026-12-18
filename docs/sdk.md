# SDKs

Two thin, dependency-free clients for the [REST API](./api.md): Python (`sdk/python`) and
TypeScript (`sdk/typescript`). They cover memory, brains, knowledge banks, experiences and
mental models, conflicts and gaps. Anything else is one call away through `request`.

They are not published to PyPI or npm yet. Install from the repo:

```sh
pip install ./sdk/python                      # Python 3.9+
cd sdk/typescript && npm ci && npm run build   # Node 18+ or a browser (needs fetch)
```

## Python

```python
from zekra import Zekra, ZekraError

z = Zekra("https://app.zekra.dev", token="cbt_...", agent_id="my-agent")

z.retain("research", "Competitor X raised prices 20% in March.", source_kind="manual")
for hit in z.recall("research", "competitor pricing", limit=5)["results"]:
    print(hit["score"], hit["content"], hit.get("citation", {}).get("quote"))

# a source text kept verbatim; recall cites it, and a primary document beats a conflicting memory
z.ingest_document("research", open("pricing.md").read(), ref="policy/pricing", authority="primary")

# learn from mistakes
z.record_experience("research", "tool_failure", "deploy", "deploy failed: lock timeout", lesson="run migrations first")
z.define_mental_model("research", "deploy-playbook", "How should I deploy?", subjects=["deploy"])
z.reflect("research", "deploy-playbook")

try:
    z.get_memory("research", "missing")
except ZekraError as e:
    print(e.status, e.code)        # 404 not_found
```

Keyword arguments are the API's fields in snake_case: `source_kind` is sent as `sourceKind`.
`None` is dropped.

## TypeScript

```ts
import { Zekra, ZekraError } from "@zekra/sdk";

const z = new Zekra("https://app.zekra.dev", { token: process.env.ZEKRA_TOKEN, agentId: "my-agent" });

await z.retain("research", "Competitor X raised prices 20% in March.", { sourceKind: "manual" });
const { results } = await z.recall("research", "competitor pricing", { limit: 5 });
console.log(results[0]?.citation?.quote);

await z.ingestDocument("research", text, { ref: "policy/pricing", authority: "primary" });
await z.recordExperience("research", "tool_failure", "deploy", "deploy failed: lock timeout", { lesson: "run migrations first" });
await z.defineMentalModel("research", "deploy-playbook", { question: "How should I deploy?", subjects: ["deploy"] });
await z.reflect("research", "deploy-playbook");
```

Options use the API's own camelCase names; `undefined` is dropped. Errors throw `ZekraError`
(`status`, `code`, `isNotFound`, `isPermissionDenied`).

## Authentication

Agents and services send an access token, which the SDKs put in `X-Zekra-Token` (see
[Authentication](./api.md#authentication)). `agent_id` / `agentId` is only an attribution label.
A server without `ZEKRA_REQUIRE_AUTH` accepts calls without a token, as a trusted console.

## Methods

| Area | Python | TypeScript |
|---|---|---|
| Memory | `retain`, `recall`, `search`, `get_memory`, `edit_memory`, `forget` | `retain`, `recall`, `search`, `getMemory`, `editMemory`, `forget` |
| Brains | `namespaces`, `brain`, `delete_brain` | `namespaces`, `brain`, `deleteBrain` |
| Knowledge banks | `ingest_document`, `list_documents`, `get_document`, `update_document`, `delete_document` | `ingestDocument`, `listDocuments`, `getDocument`, `updateDocument`, `deleteDocument` |
| Learning | `record_experience`, `list_experiences`, `define_mental_model`, `mental_model`, `mental_models`, `reflect`, `delete_mental_model` | `recordExperience`, `listExperiences`, `defineMentalModel`, `mentalModel`, `mentalModels`, `reflect`, `deleteMentalModel` |
| Conflicts and gaps | `conflicts`, `resolve_conflict`, `gaps`, `resolve_gap` | `conflicts`, `resolveConflict`, `gaps`, `resolveGap` |
| Anything else | `request(method, path, body, query)` | `request(method, path, body, query)` |

`delete_brain` / `deleteBrain` is irreversible: it sends `confirm` equal to the namespace, as the API requires.
