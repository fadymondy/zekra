import { test } from "node:test";
import assert from "node:assert/strict";
import { Zekra, ZekraError } from "../src/index.js";

type Seen = { method: string; url: string; body: unknown; headers: Record<string, string> };

function mock(reply: { status: number; body: unknown } = { status: 200, body: { ok: true } }) {
  const seen: Seen[] = [];
  const f = (async (url: string, init: RequestInit) => {
    seen.push({ method: init.method!, url, body: init.body ? JSON.parse(init.body as string) : undefined, headers: init.headers as Record<string, string> });
    return new Response(JSON.stringify(reply.body), { status: reply.status });
  }) as unknown as typeof fetch;
  return { seen, z: new Zekra("http://zk.test/", { token: "cbt_x", agentId: "agent-1", fetch: f }), last: () => seen[seen.length - 1] };
}

test("retain sends the body as given, headers set, undefined dropped", async () => {
  const m = mock();
  await m.z.retain("research", "hello", { sourceKind: "manual", importanceHint: 0.7, metadata: undefined });
  const r = m.last();
  assert.equal(r.method, "POST");
  assert.equal(r.url, "http://zk.test/api/brain/retain");
  assert.deepEqual(r.body, { namespace: "research", content: "hello", sourceKind: "manual", importanceHint: 0.7 });
  assert.equal(r.headers["X-Zekra-Token"], "cbt_x");
  assert.equal(r.headers["X-Agent-Id"], "agent-1");
  assert.equal(r.headers["Content-Type"], "application/json");
});

test("recall options go in the body", async () => {
  const m = mock();
  await m.z.recall("r", "q", { limit: 3, asOf: "2026-01-01T00:00:00Z", types: ["fact"] });
  assert.deepEqual(m.last().body, { namespace: "r", query: "q", limit: 3, asOf: "2026-01-01T00:00:00Z", types: ["fact"] });
});

test("GET builds the query string, lists are comma joined, GET has no body", async () => {
  const m = mock();
  await m.z.getMemory("r", "id 1");
  assert.equal(m.last().url, "http://zk.test/api/brain/memory?namespace=r&id=id+1");
  assert.equal(m.last().body, undefined);
  await m.z.listExperiences("r", { kinds: ["tool_failure", "task_failure"], limit: 5 });
  assert.equal(m.last().url, "http://zk.test/api/brain/experiences?namespace=r&kind=tool_failure%2Ctask_failure&limit=5");
});

test("documents", async () => {
  const m = mock();
  await m.z.ingestDocument("r", "text", { ref: "a/b", authority: "primary" });
  assert.deepEqual(m.last().body, { namespace: "r", text: "text", ref: "a/b", authority: "primary" });
  await m.z.getDocument("abc", true);
  assert.equal(m.last().url, "http://zk.test/api/brain/documents/abc?text=1");
  await m.z.updateDocument("abc", { title: "T" });
  assert.equal(m.last().method, "PATCH");
  assert.deepEqual(m.last().body, { title: "T" });
  await m.z.deleteDocument("abc");
  assert.equal(m.last().method, "DELETE");
});

test("learning", async () => {
  const m = mock();
  await m.z.recordExperience("r", "tool_failure", "deploy", "failed", { lesson: "x", evidence: { code: "55P03" } });
  assert.equal(m.last().url, "http://zk.test/api/brain/experiences");
  assert.deepEqual((m.last().body as { evidence: unknown }).evidence, { code: "55P03" });
  await m.z.defineMentalModel("r", "m", { question: "q?", subjects: ["deploy"] });
  assert.deepEqual(m.last().body, { namespace: "r", name: "m", question: "q?", subjects: ["deploy"] });
  await m.z.reflect("r");
  assert.deepEqual(m.last().body, { namespace: "r" });
  await m.z.mentalModel("r", "m");
  assert.equal(m.last().url, "http://zk.test/api/brain/mental-models?namespace=r&name=m");
});

test("deleteBrain confirms with the name", async () => {
  const m = mock();
  await m.z.deleteBrain("tmp");
  assert.deepEqual(m.last().body, { namespace: "tmp", confirm: "tmp" });
});

test("error answers become ZekraError", async () => {
  const m = mock({ status: 403, body: { error: { code: "permission_denied", message: "no write access to brain r" } } });
  await assert.rejects(m.z.retain("r", "x"), (e: unknown) => {
    assert.ok(e instanceof ZekraError);
    assert.equal(e.status, 403);
    assert.equal(e.code, "permission_denied");
    assert.equal(e.isPermissionDenied, true);
    return true;
  });
  const n = mock({ status: 404, body: { error: { code: "not_found", message: "gone" } } });
  await assert.rejects(n.z.getMemory("r", "x"), (e: unknown) => e instanceof ZekraError && e.isNotFound);
});

test("a non-JSON error body keeps its text", () => {
  const e = Zekra.toError(502, "<html>bad gateway</html>");
  assert.equal(e.status, 502);
  assert.equal(e.code, "error");
  assert.match(e.message, /bad gateway/);
});

test("no token, no header; baseUrl is required", async () => {
  const seen: Seen[] = [];
  const z = new Zekra("http://zk.test", { fetch: (async (u: string, i: RequestInit) => { seen.push({ method: i.method!, url: u, body: undefined, headers: i.headers as Record<string, string> }); return new Response("{}"); }) as unknown as typeof fetch });
  await z.ping();
  assert.equal("X-Zekra-Token" in seen[0].headers, false);
  assert.throws(() => new Zekra(""), /baseUrl is required/);
});
