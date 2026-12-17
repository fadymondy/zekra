# Learning: experiences and mental models

Zekra remembers what you tell it. The learning layer also remembers what **happened to the agent**:
a tool call that failed, a correction from the user, a task that worked. It then **consolidates**
those into *mental models*: short standing answers ("Which tools fail and what should I do
instead?") that `memory_recall` returns next to every other memory.

The design follows [Hindsight](https://github.com/hindsightai/hindsight) (MIT, Vectorize): its
experience memories, its consolidation of experiences into observations, and its mental models
(a standing answer that is rewritten as the bank learns). Zekra's version is built on what it
already has: notes, derivations and staleness, and the provider seams. No code is copied.

## Experiences

`experience_retain` / `POST /api/brain/experiences`

| Field | Notes |
|---|---|
| `kind` | `user_correction`, `tool_failure`, `task_failure`, `user_feedback`, `task_success` |
| `subject` | what it was about (a tool name, a topic). Experiences are grouped by subject |
| `summary` | what happened |
| `lesson` | what to do differently next time, or keep doing. This is the point |
| `outcome` | `failed`, `succeeded`, `corrected`, `partial` (optional) |
| `evidence` | up to 8 short key/value facts. Secrets are redacted before storage |
| `session`, `ref` | the run it came from; `ref` makes a retry idempotent |

An experience is an ordinary episodic memory (`network: experience`, `source_kind: experience`),
so it is recalled, forgotten and shared like any other. Repeats are **counted, not merged**: five
timeouts from one tool are the signal. `experience_list` filters by kind, subject and date.

## Mental models

A model is a name, a question and a scope (`kinds`, `subjects`; empty means everything).

- `mental_model_define`: create a model or change its question and scope. Text and version are kept.
- `mental_model_reflect`: rebuild one model (or all of a brain's) from the experiences in scope.
  The text is only rewritten when it changed, so reflecting on a quiet brain is free.
- `mental_model_get`: the text, its version, how many experiences it rests on and how many newer
  ones are **pending**. Without a name it lists the models.
- `mental_model_delete`: removes the model and retires its memory. The experiences stay.

The text is stored as a `belief` / `procedural` memory with `source_ref = mental_model:<name>`, derived
(`via: consolidation`) from the experiences it was built from. That gives two things for free:
recall returns it, and **forgetting a source experience marks the model stale**, so recall hides it until
the next reflect. Like every memory in a managed brain it is held as a note; a long model is several
chunks, and the model points at the first live one.

### The default reflector is extractive

With no driver registered, `mental_model_reflect` writes a deterministic summary: experiences grouped by
kind (corrections first) and by subject, each line showing how many recorded experiences back it,
recent ones weighted higher (30-day half-life), the latest lessons quoted. It costs nothing, calls no
model and gives the same text for the same experiences.

To have an LLM write the text, register a `Reflector`:

```go
brain.RegisterReflector(k, myReflector) // Reflect(ctx, ReflectRequest) (string, error); Name() string
```

If the driver errors or returns nothing, the extractive text is used and a warning is logged.

## Limits

500 experiences per reflect (newest in scope), 100 sources per derivation, 2,000 characters per
field. `experience_retain` and `mental_model_define`/`reflect`/`delete` need write access to the
brain; `experience_list` and `mental_model_get` need read.

## Schema

A new table `public.mental_models (namespace, name, question, kinds, subjects, memory_id, content_hash,
content, version, source_count, engine, …)` unique on `(namespace, name)`, and a partial index on
experience memories. Both are created idempotently by the plugin's `schema.sql`. Nothing existing changes.

## Not here yet

Hindsight also keeps *observations* (beliefs derived automatically from every retain), and refreshes
models on a trigger. Here consolidation runs when asked (`mental_model_reflect`); calling it after a
session is the job of the coding-agent hooks (P2 of ZEKRA-HINDSIGHT-GAPS).
