import json
import re
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, Iterable, List, Optional

_CAMEL = re.compile(r"_([a-z0-9])")


def _camel(key: str) -> str:
    return _CAMEL.sub(lambda m: m.group(1).upper(), key)


def _body(**fields: Any) -> Dict[str, Any]:
    """Keyword arguments to a JSON body: snake_case keys become camelCase, None is dropped."""
    return {_camel(k): v for k, v in fields.items() if v is not None}


class ZekraError(Exception):
    """An error answer from the API: `status` is the HTTP status, `code` the API's error code."""

    def __init__(self, status: int, code: str, message: str):
        super().__init__(f"{status} {code}: {message}")
        self.status, self.code, self.message = status, code, message

    @property
    def is_not_found(self) -> bool:
        return self.status == 404

    @property
    def is_permission_denied(self) -> bool:
        return self.status in (401, 403)


class Zekra:
    """Client for one Zekra server. Every method returns the decoded JSON answer (a dict) and
    raises ZekraError on an error answer. Keyword arguments are the API's fields in snake_case."""

    def __init__(self, base_url: str, token: Optional[str] = None, agent_id: Optional[str] = None,
                 timeout: float = 30.0):
        if not base_url:
            raise ValueError("base_url is required")
        self.base_url = base_url.rstrip("/")
        self.token, self.agent_id, self.timeout = token, agent_id, timeout

    # ---- transport -------------------------------------------------------------------------

    def request(self, method: str, path: str, body: Optional[dict] = None, query: Optional[dict] = None) -> Any:
        """Call any endpoint (the escape hatch for what has no method here)."""
        url = self.base_url + path
        if query:
            q = {k: ",".join(map(str, v)) if isinstance(v, (list, tuple)) else str(v).lower() if isinstance(v, bool) else v
                 for k, v in query.items() if v is not None}
            if q:
                url += "?" + urllib.parse.urlencode(q)
        data = json.dumps(body).encode("utf8") if body is not None else None
        req = urllib.request.Request(url, data=data, method=method)
        req.add_header("Accept", "application/json")
        req.add_header("User-Agent", "zekra-python/0.1.0")
        if data is not None:
            req.add_header("Content-Type", "application/json")
        if self.token:
            req.add_header("X-Zekra-Token", self.token)
        if self.agent_id:
            req.add_header("X-Agent-Id", self.agent_id)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as r:
                raw = r.read()
        except urllib.error.HTTPError as e:
            raise self._error(e.code, e.read()) from None
        return json.loads(raw) if raw else {}

    @staticmethod
    def _error(status: int, raw: bytes) -> ZekraError:
        code, message = "error", raw[:300].decode("utf8", "replace")
        try:
            err = json.loads(raw)["error"]
            code, message = err.get("code", code), err.get("message", message)
        except (ValueError, KeyError, TypeError, AttributeError):
            pass
        return ZekraError(status, code, message)

    def _post(self, path: str, **fields: Any) -> Any:
        return self.request("POST", path, _body(**fields))

    # ---- memory ----------------------------------------------------------------------------

    def ping(self) -> dict:
        return self.request("GET", "/api/brain/ping")

    def retain(self, namespace: str, content: str, **opts: Any) -> dict:
        """Store a memory. opts: source_kind, source_ref, visibility, importance_hint, metadata,
        valid_at, network, memory_type, derived_from, derived_via, owner_agent_id."""
        return self._post("/api/brain/retain", namespace=namespace, content=content, **opts)

    def recall(self, namespace: str, query: str, limit: Optional[int] = None, **opts: Any) -> dict:
        """Hybrid recall inside one brain. opts: expand_entity, min_importance, types,
        exclude_source_kinds, since, until, as_of, order_by, include_stale."""
        return self._post("/api/brain/recall", namespace=namespace, query=query, limit=limit, **opts)

    def search(self, query: str, namespaces: Optional[List[str]] = None, limit: Optional[int] = None) -> dict:
        """Recall across several brains (all the token can read when namespaces is omitted)."""
        return self._post("/api/brain/search", query=query, namespaces=namespaces, limit=limit)

    def get_memory(self, namespace: str, id: str) -> dict:
        return self.request("GET", "/api/brain/memory", query={"namespace": namespace, "id": id})

    def edit_memory(self, namespace: str, id: str, content: Optional[str] = None,
                    importance: Optional[float] = None, metadata: Optional[dict] = None) -> dict:
        return self._post("/api/brain/memory/edit", namespace=namespace, id=id, content=content,
                          importance=importance, metadata=metadata)

    def forget(self, namespace: str, id: str, reason: Optional[str] = None) -> dict:
        return self._post("/api/brain/forget", namespace=namespace, id=id, reason=reason)

    # ---- brains ----------------------------------------------------------------------------

    def namespaces(self) -> dict:
        return self.request("GET", "/api/brain/namespaces")

    def brain(self, namespace: str) -> dict:
        return self.request("GET", "/api/brain/brain", query={"namespace": namespace})

    def delete_brain(self, namespace: str) -> dict:
        """Delete a brain and everything in it. Irreversible; the API wants confirm == namespace."""
        return self._post("/api/brain/brain/delete", namespace=namespace, confirm=namespace)

    # ---- knowledge banks -------------------------------------------------------------------

    def ingest_document(self, namespace: str, text: str, **opts: Any) -> dict:
        """Keep a source text verbatim. opts: title, ref, uri, authority (primary|secondary|note),
        metadata, valid_at. Recall then cites it."""
        return self._post("/api/brain/documents", namespace=namespace, text=text, **opts)

    def list_documents(self, namespace: str, authority: Optional[str] = None, q: Optional[str] = None,
                       limit: Optional[int] = None, cursor: Optional[str] = None) -> dict:
        return self.request("GET", "/api/brain/documents", query={
            "namespace": namespace, "authority": authority, "q": q, "limit": limit, "cursor": cursor})

    def get_document(self, id: str, text: bool = False) -> dict:
        return self.request("GET", f"/api/brain/documents/{urllib.parse.quote(id, safe='')}",
                            query={"text": "1"} if text else None)

    def update_document(self, id: str, **fields: Any) -> dict:
        """fields: title, uri, authority, metadata (the text changes only by ingesting again)."""
        return self.request("PATCH", f"/api/brain/documents/{urllib.parse.quote(id, safe='')}", _body(**fields))

    def delete_document(self, id: str) -> dict:
        return self.request("DELETE", f"/api/brain/documents/{urllib.parse.quote(id, safe='')}")

    # ---- learning: experiences and mental models -------------------------------------------

    def record_experience(self, namespace: str, kind: str, subject: str, summary: str, **opts: Any) -> dict:
        """kind: user_correction | tool_failure | task_failure | user_feedback | task_success.
        opts: lesson, outcome, evidence (dict of short strings), session, ref, occurred_at."""
        return self._post("/api/brain/experiences", namespace=namespace, kind=kind, subject=subject,
                          summary=summary, **opts)

    def list_experiences(self, namespace: str, kinds: Optional[Iterable[str]] = None,
                         subjects: Optional[Iterable[str]] = None, since: Optional[str] = None,
                         limit: Optional[int] = None) -> dict:
        return self.request("GET", "/api/brain/experiences", query={
            "namespace": namespace, "kind": list(kinds) if kinds else None,
            "subject": list(subjects) if subjects else None, "since": since, "limit": limit})

    def define_mental_model(self, namespace: str, name: str, question: str = "",
                            kinds: Optional[List[str]] = None, subjects: Optional[List[str]] = None) -> dict:
        return self._post("/api/brain/mental-models", namespace=namespace, name=name, question=question,
                          kinds=kinds, subjects=subjects)

    def mental_model(self, namespace: str, name: str) -> dict:
        return self.request("GET", "/api/brain/mental-models", query={"namespace": namespace, "name": name})

    def mental_models(self, namespace: str) -> dict:
        return self.request("GET", "/api/brain/mental-models", query={"namespace": namespace})

    def reflect(self, namespace: str, name: Optional[str] = None) -> dict:
        """Rebuild one mental model, or all of the brain's when name is omitted."""
        return self._post("/api/brain/mental-models/reflect", namespace=namespace, name=name)

    def delete_mental_model(self, namespace: str, name: str) -> dict:
        return self._post("/api/brain/mental-models/delete", namespace=namespace, name=name)

    # ---- conflicts and gaps ----------------------------------------------------------------

    def conflicts(self, namespace: str, status: Optional[str] = None, memory: Optional[str] = None,
                  limit: Optional[int] = None) -> dict:
        return self.request("GET", "/api/brain/conflicts", query={
            "namespace": namespace, "status": status, "memory": memory, "limit": limit})

    def resolve_conflict(self, id: str, resolution: str, note: Optional[str] = None) -> dict:
        return self._post("/api/brain/conflicts/resolve", id=id, resolution=resolution, note=note)

    def gaps(self, namespace: str, status: Optional[str] = None, limit: Optional[int] = None) -> dict:
        return self.request("GET", "/api/brain/gaps", query={"namespace": namespace, "status": status, "limit": limit})

    def resolve_gap(self, id: str, status: str, resolution: Optional[str] = None) -> dict:
        return self._post("/api/brain/gaps/resolve", id=id, status=status, resolution=resolution)
