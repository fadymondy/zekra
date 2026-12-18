---
title: Introduction
description: Zekra is shared long-term memory for AI agents. Agents retain what they learn and recall it later, over MCP, a REST API or the zekra CLI.
order: 1
---

# Zekra

**Zekra (ذكرى) is shared long-term memory for AI agents.** An agent stores what it learns
in a *brain*. The next session, or another agent, recalls it. Coding agents, chat
assistants, your own agent fleet and your team all read from and write to the same memory.

You can reach Zekra in three ways:

| Surface | Use it when | Docs |
|---|---|---|
| **MCP server** | You want Claude Code, Claude Desktop, Cursor, Codex or Gemini CLI to use memory as tools | [MCP server](./mcp.md) |
| **`zekra` CLI** | You want to connect a client in one command, or use memory from the shell | [CLI](./cli.md) |
| **REST API** | You are building your own agent, service or integration | [REST API](./api.md) |

The hosted service runs at **https://app.zekra.dev**. It serves the web console, the REST
API and the MCP backend. You can also [self-host](./self-hosting.md) it.

## Core concepts

### Brains (namespaces)

A **brain** is a named namespace, such as `research` or `acme-backend`. Every memory
belongs to exactly one brain, and every read and write names the brain it targets. Access
is granted per brain. A brain exists as soon as it holds at least one memory. The console's
**New brain** button and `zekra brain create` store a first marker memory for you.

### Memories

A **memory** is a piece of text plus provenance:

- `sourceKind`: where it came from, such as `claude_code`, `chat` or `manual`
- `sourceRef`: a session, thread or run id
- `visibility`: `private` (the default), `team` or `global`
- `importance`: a score from 0 to 1 that the server computes. You can nudge it with `importanceHint`.
- `network` (`fact`, `experience`, `observation`, `belief`) and `memoryType` (`episodic`, `semantic`, `procedural`, `working`)
- `validAt` / `invalidAt`: when the memory became true, and when it stopped being true
- free-form `metadata`

Nothing is hard-deleted. *Forgetting* a memory sets `invalidAt`, and the history stays queryable.

### Retain and recall

- **Retain** writes a memory. The server embeds it, indexes it for keyword search, detects
  and vaults any secrets in it, decides whether it is new (the write decision below) and links
  it into the entity graph.
- **Recall** runs a hybrid search inside one brain. It fuses dense-vector and BM25 keyword
  results with reciprocal rank fusion, adds a salience signal, reranks the list and can expand
  one hop through the entity graph. Results come back with scores and provenance. You can
  filter by time (`since`, `until`, `asOf`) and order by `recent` or `oldest`.
- **Search** runs the same kind of query across every brain you can read.

### The write decision

On every retain, Zekra compares the new text with the most similar memory already in that brain:

| Decision | When |
|---|---|
| `noop` | The content is identical or nearly identical. Nothing new is stored. |
| `update` | Same subject, changed content. The new memory supersedes the old one (`supersededId`). |
| `invalidate` | The new content explicitly negates a very similar memory. The old one is retired. |
| `add` | Anything else. A new memory is stored. |

Callers never choose the decision. Retaining the same fact twice is safe, so agents can
retain freely.

### Contradictions

On retain, Zekra also checks whether the new memory contradicts any of the five most
similar valid memories in the brain. A cheap filter runs first: the memories must be
similar (cosine 0.72 or higher, below the duplicate threshold) and share words. Up to three
candidates then go to a judge. That is an LLM that must answer in a strict JSON schema
(`contradicts`, `kind`, `reason`, `confidence`, `scoped`), or a rule-based judge for negation
and changed numbers when no LLM is set. If the judge fails or times out, the write goes
through without a conflict.

A contradiction is stored as a **conflict**: a link between both memory ids with a reason
and a status. Zekra never silently drops either fact.

- An `add` that contradicts an existing memory keeps both and opens the conflict.
- An `update` that contradicts a memory written by **someone else** becomes an `add`. One
  agent cannot overwrite another agent's fact by saying the opposite. The conflict stays
  open for a person or agent to resolve.
- An `update` from the same author (a self-correction), or one the judge is unsure about,
  goes ahead. It is recorded as `resolved_keep_new`.
- An `invalidate` (an explicit negation) is recorded as a `resolved_keep_new` conflict, so
  the retraction can be audited.

Recall returns both sides of an open conflict and flags them with `conflicts`. List and
settle conflicts with `list_conflicts` and `resolve_conflict` (MCP) or
`/api/brain/conflicts` (REST).

**Which side Zekra prefers.** Each memory gets a credibility score from 0 to 1:

```
score = 0.40 × recency + 0.35 × source + 0.25 × importance
recency = 1 / (1 + age_in_days / 30)
```

The source weights are:

| Source | Weight |
|---|---|
| `manual`, `console`, `user` (written by a person) | 1.0 |
| `note`, `media` | 0.9 |
| Data sources (`datasource`, `github…`, `flowos…`, `slack`, `whatsapp`, `import`) | 0.8 |
| Agents (`claude_code`, `coder_run`, `mcp`, `agent…`) | 0.6 |
| `chat` (written by the brain's own chat) | 0.4 |
| Anything else | 0.5 |

The higher score is the preferred side. If the scores are within 0.01, the newer memory
wins. The scores and the rule are stored on the conflict (`credibility`). In recall, the
less preferred side of an open conflict ranks directly below the preferred side. The
preference only orders results and suggests a resolution: it never retires a memory.

Detection is set with `BRAIN_CONFLICT_DETECT`: `auto` (default: the LLM when one is
configured, otherwise the rules), `llm`, `heuristic` or `off`. `BRAIN_CONFLICT_MIN_SIM`
sets the similarity floor (default 0.72) and `BRAIN_CONFLICT_TIMEOUT` the judge budget
(default 5s). `BRAIN_CONFLICT_LLM_URL`, `_MODEL` and `_KEY` choose the judge model; they
default to the chat model.

### Derived memories

Some items are built from other memories:

- a summary or consolidation an agent retains with `derived_from`;
- what the brain's chat writes, which is linked to the memories it recalled in that run;
- a presentation built from the brain, which is linked to the memories and note chunks it
  used.

Each link is stored, so you can ask any item where it came from and what was built on it
(`memory_provenance`, `GET /api/brain/provenance`).

When a source is invalidated, superseded by an update, edited or deleted, everything
derived from it is **stale**. That includes items derived through other derived
memories, up to four hops. Recall leaves stale items out. Pass `include_stale` to get
them back flagged with `staleSource`, ranked at half their score. Retiring a source
also stamps the links and logs a `stale` event in the activity log. If the source comes
back, for example when a conflict resolution is reversed, its dependents are fresh again.
Links never cross brains: a source in another brain is ignored.

### Audit log

Zekra records who did what. Every retain, recall, search, edit and forget names the
agent, the person behind it, the OAuth app or token (by name), the MCP tool and session,
and how long it took. Retains record the write decision; recalls and searches record which
memories came back. Each call an agent makes is also logged on its own, with the tool,
route and status. You can filter the log by agent, op, tool, client, user and time
(`brain_activity`, `GET /api/brain/activity`).

What an agent asked is kept as a hash. The text is kept only when the caller owns the
brain, and only owners see it. `ZEKRA_AUDIT_RETENTION_DAYS` sets how long call records
and query text are kept.

### Knowledge graph

Zekra extracts entities and typed relations from memories. You can walk the graph
(`graph_traverse`), list the relations of one entity (`graph_neighbors`), find how two
entities connect (`graph_path`), and read the brain's declared entity and relation types
(`graph_ontology`). Recall uses the graph to pull in related memories.

### Knowledge gaps

When a recall returns nothing, Zekra records the query as a **gap**. Repeated misses are
counted. You can list gaps, add the missing knowledge, and then mark the gap `indexed` or
`dismissed`.

### Secrets vault

Each brain has an encrypted vault (AES-256-GCM). When retained text contains something that
looks like a credential, such as an API key, password, connection string or private key,
Zekra moves the value into the vault and replaces it in the memory with a `[secret:<name>]`
reference. You can also store secrets explicitly. Anyone who can read the brain can list
secret names. Revealing a value requires write access. See [Security](./security.md).

### Tokens and grants

Agents authenticate with an **access token** (`cbt_…`) sent in the `X-Zekra-Token` header.
A token maps to an agent identity. **Grants** give that identity `canRead` and/or `canWrite`
on specific brains. Admin tokens bypass grants. People sign in to the console with an
account (email and password, an emailed code, or Google, GitHub or Apple, with optional
two-factor authentication).

### Data sources

Connectors pull external content into a brain: inline text or markdown, a crawled URL, a
GitHub repository, a SQL query, or pushed webhook events. The content goes through the same
retain pipeline. See [Data sources](./data-sources.md).

### Knowledge banks

A brain can also keep **source documents** (a spec, a policy, a contract) word for word.
Zekra cuts each one into chunks that are exact quotes of it, and a recalled chunk carries a
`citation` with the document, chunk, character offsets and the exact quote. Each document has
an authority (`primary`, `secondary` or `note`) that ranks it and decides which source wins when
two disagree. See [Knowledge banks](./knowledge-banks.md).

### Chat

`brain_chat` / `POST /api/brain/chat` asks a brain a question. A tool-calling agent uses the
brain's own recall, search and graph tools, and answers only from what it found. It returns
citations and a trace of the tool calls it made.

## Quickstart

```sh
# 1. Install the CLI
curl -fsSL https://app.zekra.dev/install.sh | sh

# 2. Save your token (get one from the console, see the Quickstart page)
zekra auth login --token cbt_...

# 3. Wire Zekra into your client
zekra mcp:install claude-code --brain my-project
```

Restart the client. The `memory_recall`, `memory_retain` and other memory tools are now
available. The [Quickstart](./quickstart.md) walks through each step, including how to get
a token.

## Next steps

- [Quickstart](./quickstart.md): account, brain, token and a connected agent
- [MCP server](./mcp.md): every tool and client setup
- [CLI](./cli.md): `zekra` commands and the Claude Code plugin
- [REST API](./api.md): endpoints, payloads, errors and events
- [Data sources](./data-sources.md) · [Knowledge banks](./knowledge-banks.md) · [Benchmarks](./benchmarks.md) · [SDKs](./sdk.md) · [Capture hook](./capture-hook.md) · [Security](./security.md) · [Self-hosting](./self-hosting.md)
