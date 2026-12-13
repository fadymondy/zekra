---
title: Reporting and moderation
description: How members report shared brains and notes, how moderators disable or remove them, and every path a disabled item is blocked on.
order: 9
---

# Reporting and moderation

Anyone signed in can report a shared brain or a note that is not theirs. Moderators and admins review the reports and
can **disable**, **remove** or **dismiss** them. The public policy is on [zekra.dev/en/reporting](https://zekra.dev/en/reporting).

## Reporting

`POST /api/reports` with `{ "targetKind": "note" | "brain", "targetId": "…", "reason": "…", "details": "…" }`.

- The reason is one of `child_safety`, `intimate_images`, `violence`, `hate`, `harassment`, `privacy`, `fraud`, `malware`,
  `copyright`, `illegal`, `spam`, `other`.
- A report stores the reason, the details, the reporter, the target, the brain and the time.
- You cannot report your own content (403) or something you cannot see (404). Access tokens and OAuth apps cannot report:
  a person does.
- Limits: 5 reports an hour and 20 a day per reporter. Reporting the same target twice returns the first report.
- The owner is never told who reported.

In the apps: the web console (note menu → **Report this note**, brain overview → **Report**) and Zekra Desktop (note menu
and brain context menu → **Report…**).

## The queue

Open **Moderation** (`/moderation`, for users with the `moderator`, `admin` or `owner` role).

| Decision | What happens |
|---|---|
| **Disable** | Hidden from everyone except the owner and admins. The owner can still read it, but not edit it. Reversible. |
| **Remove** | Hidden from the owner too. Only moderators and admins can still open it. Reversible by a moderator. |
| **Dismiss** | The report is closed, the content is left alone. |
| **Restore** | Undoes a disable or remove (for example an upheld appeal). The note is indexed again. |

Every report and decision is written to the audit log (`GET /api/moderation/audit`, the **Audit log** tab). The owner gets an
in-app notice and a push in English and Arabic that names the appeal address (`ZEKRA_APPEAL_EMAIL`, default `info@3x1.io`).
`GET /api/me/moderation` lists what happened to a user's own content.

## What "disabled" blocks

A **disabled brain** answers 403 to every member and every credential of those members, and disappears from their brain
lists. A **disabled note** is treated like a deleted one for everyone except its author, moderators and admins:

| Path | Behaviour |
|---|---|
| Web console, `GET /api/notes`, `GET /api/notes/{id}` and its versions | not listed, 404 |
| Sync (`GET /api/notes?since=`) for the apps | a bare tombstone, so the apps delete their copy |
| Recall and search (REST) | the note's chunks are retired, so it is not returned |
| MCP `memory_recall`, `note_*`, with an access token or an OAuth app | same as REST: enforcement is at the API the MCP tools call |
| Graph, memory explorer, tags | the note's node is removed, its tags are not counted |
| Public presentation share links of a disabled brain | stop opening |

## Tests

`plugins/brain/internal/brain/moderation_test.go` runs the whole flow on a real database: B reports A's note, a moderator
disables it, and B no longer sees it through REST, sync, graph, REST recall, MCP (access token and OAuth) while A still does;
then restore, remove, dismiss, the brain-level disable, role gates, the rate limit, and the owner notice. Run it with
`TEST_DATABASE_URL=… go test ./plugins/brain/internal/brain -run Moderation`.
