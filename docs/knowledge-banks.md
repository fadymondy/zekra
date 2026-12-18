---
title: Knowledge banks
description: Keep source documents verbatim in a brain, get the exact quote, document, chunk and offsets back on every recall, and rank official sources above notes with document authority.
order: 10
---

# Knowledge banks

A **knowledge bank** is the part of a brain that holds *source documents*: a spec, a
policy, a contract, an article, a runbook. A memory is something an agent *learned*; a bank
document is the text it *learned it from*. Zekra keeps the document word for word, cuts it
into chunks that are exact quotes of it, and indexes every chunk for recall. When recall
returns one of those chunks it says where the words came from.

Three things set a bank document apart from a memory or a note:

| | What it means |
|---|---|
| **Verbatim storage** | The text is stored exactly as sent. Nothing is summarised, translated or rewritten. The one change is the secret redaction every write already gets (see [Secrets](#secrets)). |
| **Citations** | A recalled chunk carries a `citation`: document id, title, chunk number, character offsets and the exact quote. The citation is checked against the stored text before it is returned. |
| **Document authority** | Each document is `primary`, `secondary` or `note`. Authority nudges ranking, breaks ties, and decides which side wins when two sources disagree. |

The idea of a bank that keeps the documents it learned from, so an answer can point back at
the exact text, comes from [Hindsight](https://github.com/hindsightai/hindsight) (MIT
licence). Nothing is copied from it: the schema, the chunking, the citation check and the
authority rules here are Zekra's own.

## A first document

```sh
curl -sS https://app.zekra.dev/api/brain/documents \
  -H "X-Zekra-Token: $ZEKRA_TOKEN" -H "Content-Type: application/json" \
  -d '{
    "namespace": "policies",
    "ref": "handbook/refunds.md",
    "title": "Refund policy",
    "uri": "https://example.com/handbook/refunds",
    "authority": "secondary",
    "text": "# Refunds\n\nA customer may return an item within 30 days of delivery. …"
  }'
```

```json
{
  "id": "0b6c9f0e-5d0a-4c55-9a52-0a3f6f7a8f11",
  "namespace": "policies",
  "ref": "handbook/refunds.md",
  "title": "Refund policy",
  "uri": "https://example.com/handbook/refunds",
  "authority": "secondary",
  "version": 1,
  "chunks": 3,
  "length": 2410,
  "sha256": "9f2e…",
  "indexed": true,
  "createdAt": "2026-12-18T05:30:00Z",
  "updatedAt": "2026-12-18T05:30:00Z",
  "decision": "add",
  "retainedChunks": 3
}
```

Then recall as usual. A hit that is a chunk of a bank document carries its `citation`:

```sh
curl -sS https://app.zekra.dev/api/brain/recall \
  -H "X-Zekra-Token: $ZEKRA_TOKEN" -H "Content-Type: application/json" \
  -d '{"namespace":"policies","query":"how long do customers have to return an item","limit":3}'
```

```json
{
  "results": [
    {
      "id": "7a1d…",
      "content": "A customer may return an item within 30 days of delivery. …",
      "score": 0.91,
      "memoryType": "semantic",
      "sourceKind": "knowledge_document",
      "sourceRef": "kbdoc:0b6c9f0e-5d0a-4c55-9a52-0a3f6f7a8f11#0",
      "citation": {
        "documentId": "0b6c9f0e-5d0a-4c55-9a52-0a3f6f7a8f11",
        "title": "Refund policy",
        "uri": "https://example.com/handbook/refunds",
        "ref": "handbook/refunds.md",
        "authority": "secondary",
        "version": 1,
        "chunk": 0,
        "chunks": 3,
        "start": 0,
        "end": 812,
        "quote": "# Refunds\n\nA customer may return an item within 30 days of delivery. …"
      }
    }
  ]
}
```

`start` and `end` are **character** offsets (Unicode code points, not bytes) into the
document's text, `end` exclusive, and `quote` is exactly `text[start:end]`.

## How a document is stored

1. **Redact.** Secrets found in the text are lifted into the vault, as for every write. The
   vault names are listed in the document's `redacted` field. Everything else is kept as
   sent.
2. **Chunk.** The text is cut into chunks that are exact substrings of it. The cut prefers
   markdown headings, then paragraphs, then sentences, and a chunk is at most **1,600
   characters**. A heading only starts a new chunk once the current one has reached 200
   characters, so a heading followed directly by another heading does not become a chunk of
   its own. No title is prefixed and no whitespace is rewritten, so a chunk always matches the
   document byte for byte.
3. **Retain.** Each chunk goes through the ordinary write pipeline as a memory with
   `sourceKind` `knowledge_document` and `sourceRef` `kbdoc:<document id>#<chunk>`. Recall,
   BM25, the L1 cache, derivations and conflict detection therefore work on chunks with no
   special cases.

### Versions

Send the same `ref` again and the document becomes a new **version**. Zekra compares the new
text to the live chunks and only does the work that changed:

| Situation | Result |
|---|---|
| Same `ref`, same text | `decision: "noop"`, same version, nothing re-embedded |
| Same `ref`, changed text | `decision: "update"`, version + 1. Chunks whose text is unchanged are kept, new and changed chunks are embedded, chunks that no longer exist are invalidated (`removedChunks`). Whatever was *derived* from an invalidated chunk is marked stale, see [Provenance](./api.md#provenance). |
| New `ref` | `decision: "add"`, version 1 |
| No `ref` | The text itself is the identity: the same text again is a `noop`, different text is a new document |

Every ingest also **reconciles the index with the text**. If the embedder was down, or someone
forgot a chunk memory, the document shows `indexed: false` (with an `indexError` when there is
one) and the chunk table shows which chunk is missing. Sending the same text again writes the
missing chunks (`decision: "noop"`, `retainedChunks` greater than 0, same version) and removes
duplicate chunk memories. Nothing else is touched.

Two ingests of one `ref` at the same moment are serialised with a Postgres advisory lock, so
they cannot create two documents.

### Deleting

`DELETE /api/brain/documents/{id}` removes the chunks from recall (and marks what was derived
from them stale) and **tombstones** the document: the row stays, with `deletedAt` set, and the
`ref` can be used again for a new document.

### What a bank does not do

- Chunks are not turned into [notes](./api.md): `notes_adopt` leaves bank chunks alone. A chunk
  cannot be edited with `memory_edit` (`invalid_argument`): change the document instead. If a
  chunk memory is forgotten, it is missing from recall until the same text is ingested again.
- A plain `memory_retain` can never claim to be a bank chunk: a write with
  `sourceKind: "knowledge_document"` or a `kbdoc:` `sourceRef` is rejected with
  `invalid_argument`.
- Conflict checks run against the rest of the brain for the first **40** chunks of an ingest
  (each check is a vector search plus a judge). Chunks beyond that are stored and indexed but
  not conflict-scanned.

## Authority

Every document has an authority. The default is `secondary`.

| Level | Use it for |
|---|---|
| `primary` (alias `official`) | The source of truth: the signed contract, the published policy, the specification. |
| `secondary` | Documentation, articles, reference material. The default. |
| `note` | Working notes, drafts, meeting minutes. |

Authority does three things:

1. **Ranking.** A hit from a higher-authority document is nudged up: `primary` by +10 %,
   `secondary` by +5 %, `note` by 0, applied to the hit's score. Neighbouring ranks differ by a
   few percent, so an official source rises a few places above equally relevant text and never
   above something clearly more relevant. Equal scores are broken by authority. Memories that
   are not bank chunks rank as before. Set **`BRAIN_AUTHORITY_BOOST`** to scale the nudge: `1`
   is the default, `0` turns it off (only the tie-break stays), the maximum is `10`; a value
   outside 0 to 10 is ignored.
2. **Conflicts.** When two memories disagree, the side that comes from the higher-authority
   document is the one Zekra prefers. A plain write can never supersede or retract a bank
   chunk: it is kept as a separate memory and the contradiction is recorded, see
   [Conflicts](./api.md#conflicts).
3. **Who may say so.** Creating, changing, promoting, demoting or deleting a `primary`
   document needs **brain-admin rights**: the brain's owner, an admin, or a write token.
   An OAuth-connected MCP app cannot. Anyone with write access can set `secondary` and `note`.

## REST API

Access follows the brain: reads need read access, writes need write access (a signed-in user
with access to the brain, an `X-Zekra-Token` with the right grant, or an OAuth-connected MCP
app). Every write publishes a `document` event on the [SSE stream](./api.md#realtime-events-sse).

| Method and path | What it does |
|---|---|
| `POST /api/brain/documents` | Ingest a document or a new version. `201` for a new document, `200` for a new version, new labels or no change. |
| `GET /api/brain/documents?namespace=&authority=&q=&limit=&cursor=` | List documents, newest change first, without their text. `q` matches part of the title or ref. `limit` defaults to 50, at most 200. Returns `{documents, nextCursor}`. |
| `GET /api/brain/documents/{id}` | One document with its chunk table (`chunkList`: index, start, end, sha256, indexed). Add `?text=1` for the full text and each chunk's text. |
| `PATCH /api/brain/documents/{id}` | Change `title`, `uri`, `authority` or `metadata` (replaces the labels). The text is not changed here: ingest it again with the same `ref`. |
| `DELETE /api/brain/documents/{id}` | Tombstone the document and remove its chunks from recall. |

Body of `POST /api/brain/documents`:

| Field | Type | Notes |
|---|---|---|
| `namespace` | string | Required. The brain. |
| `text` | string | Required. The document as written, valid UTF-8 without NUL bytes. At most 1 MiB. |
| `ref` | string | Your stable key (a path, URL or id). The same `ref` again is a new version. At most 512 bytes. |
| `title` | string | Default: the first line of the text, or the `ref`. At most 300 characters. |
| `uri` | string | Where the document lives. Shown in citations. At most 2,048 bytes. |
| `authority` | string | `primary` (or `official`), `secondary` (default) or `note`. |
| `metadata` | object | Free-form labels, at most 16 KiB. |
| `validAt` | RFC 3339 | When the document was written, for backfills. |

The response is the document plus `decision` (`add`, `update` or `noop`), `retainedChunks` (chunk
memories written: new, changed or repaired), `removedChunks` and `conflicts` (contradictions the
new chunks raised). `indexed` is `true` when every chunk of this version is in recall.

Errors use the [usual shape](./api.md#errors): `invalid_argument` (400: missing namespace or
text, a field over its limit, an unknown authority), `permission_denied` (403: no access to the
brain, or `primary` without admin rights), `not_found` (404) and `unavailable` or `no_embedder`
(503). When the embedder is down the document is still stored and `indexed` is `false`: ingest
it again once the embedder is back.

## MCP tools

The five tools are thin wrappers over the REST calls above. Access is what the token needs on
the brain: *write* for `document_retain`, `document_update` and `document_delete`, *read* for
`document_get` and `document_list`. `memory_recall` needs no change: it returns the `citation`
by itself.

| Tool | Arguments | REST |
|---|---|---|
| `document_retain` | `namespace`, `text` (required); `title`, `ref`, `uri`, `authority`, `metadata`, `valid_at` | `POST /api/brain/documents` |
| `document_get` | `id` (required); `include_text` | `GET /api/brain/documents/{id}` |
| `document_list` | `namespace` (required); `authority`, `query`, `limit`, `cursor` | `GET /api/brain/documents` |
| `document_update` | `id` (required); `title`, `uri`, `authority`, `metadata` | `PATCH /api/brain/documents/{id}` |
| `document_delete` | `id` (required) | `DELETE /api/brain/documents/{id}` |

## Limits

| | |
|---|---|
| Text per document | 1 MiB |
| Chunk size | 1,600 characters (a heading starts a new chunk after 200) |
| Title | 300 characters |
| `ref` | 512 bytes |
| `uri` | 2,048 bytes |
| `metadata` | 16 KiB |
| Conflict-scanned chunks per ingest | 40 |
| `GET /api/brain/documents` page | 50 by default, 200 at most |

## Secrets

Secrets in the text are detected and moved to the [vault](./security.md) before the text is cut,
exactly as for `memory_retain`. Each secret is replaced by a reference of the form
`[secret:<name>]` in the stored text and its chunks, and `redacted` lists the vault names. This
is the only change made to a document. If a document must be kept byte for byte, keep secrets
out of it.

## Storage

Documents live in `public.knowledge_documents` (created by `zekractl migrate` from the brain
plugin's `schema.sql`, with `CREATE TABLE IF NOT EXISTS`, so migrating an existing database adds
the table and touches nothing else). The row holds the text (`body`), its `body_sha256`, the
version, the chunk table as JSON (`chunks`), how far the index has caught up
(`indexed_version`, `index_error`), the names of redacted secrets and the labels. A document is
unique by `(namespace, ref)` when it has a `ref` and by `(namespace, body_sha256)` when it has
none, among live (not deleted) rows. The chunks themselves are ordinary rows of the memory
table.
