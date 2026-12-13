# UGC report + moderation: proof (13 Dec 2026, test accounts only)

Real console (Next dev) + the real brain plugin + a real Postgres. Four test users: Alice (owner), Bob (member of Alice's
brain), Mona (moderator), Adam (admin). No production system was touched.

Flow, in the order of the screenshots:

1. `ugc-1` Bob opens Alice's note, "…" menu → **Report this note**.
2. `ugc-2` the report dialog (English, desktop). `ugc-3b` the same in Arabic (RTL) at phone width.
3. `ugc-3` report sent.
4. `ugc-4` Mona's queue shows the report, the note and the three decisions. `ugc-5` confirm **Disable**. `ugc-6` the Disabled tab.
   `ugc-7` the audit log. `ugc-7b` the queue in Arabic, dark.
5. `ugc-8` Bob's notes list no longer has the note. `ugc-9` Bob opening the note's link: "This note doesn't exist or was deleted."
6. `ugc-10` Alice still opens it, with the banner that names the appeal address. `ugc-11` Alice's notice page.

API results from the same run (`REST` = POST /api/brain/recall as Bob, `MCP` = memory_recall with Bob's access token):

```
BEFORE  B sees it  -> REST recall: true  | MCP recall: true  | GET note: 200
AFTER   B sees it  -> REST recall: false | MCP recall: false | GET note: 404 | in B's list: false
A GET note: 200
audit actions: report:u-bob, disable:u-mod
RESULT: PASS
```

Automated (CI-able) proof: `go test ./plugins/brain/internal/brain -run Moderation` (TestModerationEndToEndNote,
TestModerationEndToEndBrain, TestModerationReportRateLimit) and the whole brain suite on a Postgres with the repo's extensions.
