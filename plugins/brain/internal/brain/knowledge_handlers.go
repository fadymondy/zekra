package brain

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

/*
Knowledge banks REST (knowledge.go). Gated like notes: a signed-in user with access
to the brain, an X-Zekra-Token with a read/write grant, or an OAuth-connected MCP
app. Every write publishes an SSE `document` event on /api/brain/events.

	POST   /api/brain/documents        {namespace,text,title?,ref?,uri?,authority?,metadata?,validAt?}
	                                   → 201 a new document | 200 a new version / labels / unchanged
	                                   {id, version, decision: add|update|noop, retainedChunks, removedChunks,
	                                    conflicts, indexed, indexError, …}
	GET    /api/brain/documents?namespace=&authority=&q=&limit=&cursor=     (no text)
	GET    /api/brain/documents/{id}?text=1        the document with its chunk table (offsets, hashes, indexed)
	PATCH  /api/brain/documents/{id}   {title?,uri?,authority?,metadata?}   the text is not changed here
	DELETE /api/brain/documents/{id}   tombstone: the chunks leave recall, the row stays

Authority is primary (alias official) > secondary (the default) > note. Creating,
changing, promoting, demoting or deleting a PRIMARY document needs brain-admin
rights (brain owner, admin, or a write token; never an OAuth-connected app): the
level means "the source of truth", so it is not something every writer can claim.
*/

// documentBody is the ingest request.
type documentBody struct {
	Namespace string         `json:"namespace"`
	Ref       string         `json:"ref"`
	Title     string         `json:"title"`
	URI       string         `json:"uri"`
	Text      string         `json:"text"`
	Authority string         `json:"authority"`
	Metadata  map[string]any `json:"metadata"`
	ValidAt   *time.Time     `json:"validAt"`
}

// docMaxBody is the most one request body may be: the 1 MiB text, JSON-escaped (a
// client that writes every non-ASCII character as \uXXXX triples it), plus labels.
const docMaxBody = 3*docMaxBytes + 64<<10

func (s *Service) mountKnowledge(r chi.Router, sec func(http.HandlerFunc) http.HandlerFunc) {
	r.Post("/api/brain/documents", sec(s.KnowledgeIngest))
	r.Get("/api/brain/documents", sec(s.KnowledgeList))
	r.Get("/api/brain/documents/{id}", sec(s.KnowledgeGet))
	r.Patch("/api/brain/documents/{id}", sec(s.KnowledgePatch))
	r.Delete("/api/brain/documents/{id}", sec(s.KnowledgeDelete))
}

func (s *Service) publishDocument(action string, d *KnowledgeDocument) {
	if d == nil {
		return
	}
	s.hub.publish("document", map[string]any{
		"namespace": d.Namespace, "id": d.ID, "action": action, "version": d.Version,
		"authority": d.Authority, "updatedAt": d.UpdatedAt,
	})
}

// loadDocumentFor loads a document and checks the caller's access to its brain. A
// brain the caller cannot read does not reveal that the document exists.
func (s *Service) loadDocumentFor(w http.ResponseWriter, r *http.Request, write, withText bool) (*KnowledgeDocument, bool) {
	d, err := s.Store.GetDocument(r.Context(), chi.URLParam(r, "id"), withText)
	if err != nil {
		writeErr(w, err)
		return nil, false
	}
	if !s.canRead(r, d.Namespace) {
		writeErr(w, ErrNotFound)
		return nil, false
	}
	if write && !s.canWrite(r, d.Namespace) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no write access to brain "+d.Namespace))
		return nil, false
	}
	return d, true
}

// KnowledgeIngest — POST /api/brain/documents.
func (s *Service) KnowledgeIngest(w http.ResponseWriter, r *http.Request) {
	if !s.noteWriteGuard(w, r) {
		return
	}
	var in documentBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, docMaxBody)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "bad JSON body (the text may be at most 1 MiB)"))
		return
	}
	if strings.TrimSpace(in.Namespace) == "" {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "namespace is required"))
		return
	}
	ns := strings.TrimSpace(in.Namespace)
	if !s.canWriteOrClaim(r, ns) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no write access to brain "+ns))
		return
	}
	res, err := s.Store.IngestDocument(r.Context(), DocumentInput{
		Namespace: ns, Ref: in.Ref, Title: in.Title, URI: in.URI, Text: in.Text, Authority: in.Authority,
		Metadata: in.Metadata, ValidAt: in.ValidAt, By: s.identify(r).agent, PrimaryOK: s.canAdmin(r, ns),
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	s.publishDocument(res.Decision, &res.KnowledgeDocument)
	code := http.StatusOK
	if res.Decision == "add" {
		code = http.StatusCreated
	}
	writeJSON(w, code, res)
}

// KnowledgeList — GET /api/brain/documents?namespace=&authority=&q=&limit=&cursor=
func (s *Service) KnowledgeList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns := strings.TrimSpace(q.Get("namespace"))
	if !s.canRead(r, ns) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "no read access to brain "+ns))
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := s.Store.ListDocuments(r.Context(), DocumentQuery{Namespace: ns, Authority: q.Get("authority"),
		Q: q.Get("q"), Limit: limit, Cursor: q.Get("cursor")})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// KnowledgeGet — GET /api/brain/documents/{id}?text=1
func (s *Service) KnowledgeGet(w http.ResponseWriter, r *http.Request) {
	t := r.URL.Query().Get("text")
	d, ok := s.loadDocumentFor(w, r, false, t == "1" || t == "true")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// KnowledgePatch — PATCH /api/brain/documents/{id}: title, uri, authority, metadata.
func (s *Service) KnowledgePatch(w http.ResponseWriter, r *http.Request) {
	if !s.noteWriteGuard(w, r) {
		return
	}
	d, ok := s.loadDocumentFor(w, r, true, false)
	if !ok {
		return
	}
	var in struct {
		Title     *string        `json:"title"`
		URI       *string        `json:"uri"`
		Authority *string        `json:"authority"`
		Metadata  map[string]any `json:"metadata"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "bad JSON body"))
		return
	}
	out, err := s.Store.UpdateDocument(r.Context(), d.ID, DocumentPatch{Title: in.Title, URI: in.URI,
		Authority: in.Authority, Metadata: in.Metadata}, s.canAdmin(r, d.Namespace))
	if err != nil {
		writeErr(w, err)
		return
	}
	s.publishDocument("update", out)
	writeJSON(w, http.StatusOK, out)
}

// KnowledgeDelete — DELETE /api/brain/documents/{id}
func (s *Service) KnowledgeDelete(w http.ResponseWriter, r *http.Request) {
	if !s.noteWriteGuard(w, r) {
		return
	}
	d, ok := s.loadDocumentFor(w, r, true, false)
	if !ok {
		return
	}
	out, err := s.Store.DeleteDocument(r.Context(), d.ID, s.canAdmin(r, d.Namespace))
	if err != nil {
		writeErr(w, err)
		return
	}
	s.publishDocument("delete", out)
	writeJSON(w, http.StatusOK, out)
}
