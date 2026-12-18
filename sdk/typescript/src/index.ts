// Zekra TypeScript SDK: a thin, dependency-free client for the Zekra brain REST API.
// Node 18+ and browsers (it only needs `fetch`). See docs/sdk.md.

export type Json = Record<string, unknown>;
export type Authority = "primary" | "secondary" | "note";
export type ExperienceKind = "user_correction" | "tool_failure" | "task_failure" | "user_feedback" | "task_success";

export interface Citation {
  documentId: string; title: string; uri?: string; ref?: string; authority: Authority;
  version: number; chunk: number; chunks: number; start: number; end: number; quote: string;
}
export interface Recalled {
  id: string; content: string; score: number; network?: string; memoryType?: string; sourceKind?: string;
  sourceRef?: string; importance?: number; validAt?: string; citation?: Citation; [k: string]: unknown;
}
export interface RetainResult { id: string; decision: "add" | "update" | "invalidate" | "noop"; importance?: number; [k: string]: unknown }
export interface RecallResult { results: Recalled[]; [k: string]: unknown }

export interface RetainOptions {
  sourceKind?: string; sourceRef?: string; visibility?: "private" | "team" | "global"; importanceHint?: number;
  metadata?: Json; validAt?: string; network?: string; memoryType?: string; derivedFrom?: string[];
  derivedVia?: string; ownerAgentId?: string;
}
export interface RecallOptions {
  limit?: number; expandEntity?: boolean; minImportance?: number; types?: string[]; excludeSourceKinds?: string[];
  since?: string; until?: string; asOf?: string; orderBy?: "recent" | "oldest"; includeStale?: boolean;
}
export interface DocumentOptions { title?: string; ref?: string; uri?: string; authority?: Authority; metadata?: Json; validAt?: string }
export interface ExperienceOptions {
  lesson?: string; outcome?: "failed" | "succeeded" | "corrected" | "partial"; evidence?: Record<string, string>;
  session?: string; ref?: string; occurredAt?: string;
}

/** An error answer from the API. `status` is the HTTP status, `code` the API's error code. */
export class ZekraError extends Error {
  constructor(readonly status: number, readonly code: string, message: string) {
    super(`${status} ${code}: ${message}`);
    this.name = "ZekraError";
  }
  get isNotFound(): boolean { return this.status === 404; }
  get isPermissionDenied(): boolean { return this.status === 401 || this.status === 403; }
}

export interface ZekraOptions {
  token?: string; agentId?: string; timeoutMs?: number;
  /** Override for tests or non-global fetch. */
  fetch?: typeof fetch;
}

type Query = Record<string, string | number | boolean | string[] | undefined | null>;

const strip = (o: Json): Json => Object.fromEntries(Object.entries(o).filter(([, v]) => v !== undefined && v !== null));

export class Zekra {
  private readonly base: string;
  private readonly opts: ZekraOptions;

  constructor(baseUrl: string, opts: ZekraOptions = {}) {
    if (!baseUrl) throw new Error("baseUrl is required");
    this.base = baseUrl.replace(/\/+$/, "");
    this.opts = opts;
  }

  /** Call any endpoint (the escape hatch for what has no method here). */
  async request<T = Json>(method: string, path: string, body?: Json, query?: Query): Promise<T> {
    let url = this.base + path;
    if (query) {
      const q = new URLSearchParams();
      for (const [k, v] of Object.entries(query)) {
        if (v === undefined || v === null) continue;
        q.set(k, Array.isArray(v) ? v.join(",") : String(v));
      }
      const s = q.toString();
      if (s) url += "?" + s;
    }
    const headers: Record<string, string> = { Accept: "application/json" };
    if (body !== undefined) headers["Content-Type"] = "application/json";
    if (this.opts.token) headers["X-Zekra-Token"] = this.opts.token;
    if (this.opts.agentId) headers["X-Agent-Id"] = this.opts.agentId;
    const ctl = new AbortController();
    const timer = setTimeout(() => ctl.abort(), this.opts.timeoutMs ?? 30000);
    try {
      const res = await (this.opts.fetch ?? fetch)(url, {
        method, headers, body: body === undefined ? undefined : JSON.stringify(body), signal: ctl.signal,
      });
      const text = await res.text();
      if (!res.ok) throw Zekra.toError(res.status, text);
      return (text ? JSON.parse(text) : {}) as T;
    } finally {
      clearTimeout(timer);
    }
  }

  static toError(status: number, text: string): ZekraError {
    let code = "error", message = text.slice(0, 300);
    try {
      const e = JSON.parse(text)?.error;
      if (e) { code = e.code ?? code; message = e.message ?? message; }
    } catch { /* not JSON: keep the text */ }
    return new ZekraError(status, code, message);
  }

  private post<T = Json>(path: string, body: Json): Promise<T> { return this.request<T>("POST", path, strip(body)); }

  // ---- memory
  ping() { return this.request("GET", "/api/brain/ping"); }
  retain(namespace: string, content: string, opts: RetainOptions = {}) {
    return this.post<RetainResult>("/api/brain/retain", { namespace, content, ...opts });
  }
  recall(namespace: string, query: string, opts: RecallOptions = {}) {
    return this.post<RecallResult>("/api/brain/recall", { namespace, query, ...opts });
  }
  /** Recall across several brains (all the token can read when namespaces is omitted). */
  search(query: string, opts: { namespaces?: string[]; limit?: number } = {}) {
    return this.post<RecallResult>("/api/brain/search", { query, ...opts });
  }
  getMemory(namespace: string, id: string) { return this.request("GET", "/api/brain/memory", undefined, { namespace, id }); }
  editMemory(namespace: string, id: string, patch: { content?: string; importance?: number; metadata?: Json }) {
    return this.post("/api/brain/memory/edit", { namespace, id, ...patch });
  }
  forget(namespace: string, id: string, reason?: string) { return this.post("/api/brain/forget", { namespace, id, reason }); }

  // ---- brains
  namespaces() { return this.request("GET", "/api/brain/namespaces"); }
  brain(namespace: string) { return this.request("GET", "/api/brain/brain", undefined, { namespace }); }
  /** Delete a brain and everything in it. Irreversible; the API wants confirm == namespace. */
  deleteBrain(namespace: string) { return this.post("/api/brain/brain/delete", { namespace, confirm: namespace }); }

  // ---- knowledge banks
  ingestDocument(namespace: string, text: string, opts: DocumentOptions = {}) {
    return this.post("/api/brain/documents", { namespace, text, ...opts });
  }
  listDocuments(namespace: string, q: { authority?: Authority; q?: string; limit?: number; cursor?: string } = {}) {
    return this.request("GET", "/api/brain/documents", undefined, { namespace, ...q });
  }
  getDocument(id: string, withText = false) {
    return this.request("GET", `/api/brain/documents/${encodeURIComponent(id)}`, undefined, withText ? { text: "1" } : undefined);
  }
  updateDocument(id: string, fields: { title?: string; uri?: string; authority?: Authority; metadata?: Json }) {
    return this.request("PATCH", `/api/brain/documents/${encodeURIComponent(id)}`, strip(fields));
  }
  deleteDocument(id: string) { return this.request("DELETE", `/api/brain/documents/${encodeURIComponent(id)}`); }

  // ---- learning: experiences and mental models
  recordExperience(namespace: string, kind: ExperienceKind, subject: string, summary: string, opts: ExperienceOptions = {}) {
    return this.post("/api/brain/experiences", { namespace, kind, subject, summary, ...opts });
  }
  listExperiences(namespace: string, q: { kinds?: string[]; subjects?: string[]; since?: string; limit?: number } = {}) {
    return this.request("GET", "/api/brain/experiences", undefined, {
      namespace, kind: q.kinds, subject: q.subjects, since: q.since, limit: q.limit });
  }
  defineMentalModel(namespace: string, name: string, opts: { question?: string; kinds?: string[]; subjects?: string[] } = {}) {
    return this.post("/api/brain/mental-models", { namespace, name, ...opts });
  }
  mentalModel(namespace: string, name: string) { return this.request("GET", "/api/brain/mental-models", undefined, { namespace, name }); }
  mentalModels(namespace: string) { return this.request("GET", "/api/brain/mental-models", undefined, { namespace }); }
  /** Rebuild one mental model, or all of the brain's when name is omitted. */
  reflect(namespace: string, name?: string) { return this.post("/api/brain/mental-models/reflect", { namespace, name }); }
  deleteMentalModel(namespace: string, name: string) { return this.post("/api/brain/mental-models/delete", { namespace, name }); }

  // ---- conflicts and gaps
  conflicts(namespace: string, q: { status?: string; memory?: string; limit?: number } = {}) {
    return this.request("GET", "/api/brain/conflicts", undefined, { namespace, ...q });
  }
  resolveConflict(id: string, resolution: string, note?: string) { return this.post("/api/brain/conflicts/resolve", { id, resolution, note }); }
  gaps(namespace: string, q: { status?: string; limit?: number } = {}) { return this.request("GET", "/api/brain/gaps", undefined, { namespace, ...q }); }
  resolveGap(id: string, status: string, resolution?: string) { return this.post("/api/brain/gaps/resolve", { id, status, resolution }); }
}
