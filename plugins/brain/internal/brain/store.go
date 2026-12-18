package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/togo-framework/togo"
	"os"
	"strconv"
	"strings"
	"time"
)

// classifyMemory picks the (network, memory_type) pair for a write.
//
// The schema DESIGNS a taxonomy — memory_type ∈ episodic|semantic|procedural|
// working and network ∈ fact|experience|observation|belief, both CHECK-constrained
// — but the insert used to hardcode 'experience','episodic' for every row. So both
// columns carried exactly one value each (verified: 5,329/5,329 flowos rows
// 'episodic'/'experience') while the real distinction lived in metadata->>'type'.
// Two dedicated typed columns that say nothing, and the meaningful axis buried in
// JSON.
//
// They are genuinely different axes and both are worth having:
//
//	memory_type = the COGNITIVE class, which consolidation/demotion policy keys on
//	              (a venture description is a durable fact; a post is an event).
//	metadata.type = the DOMAIN type (post, issue, venture…), used for filtering.
//
// A caller may state either explicitly; otherwise derive from the domain type,
// falling back to source_kind when a brain stores no type at all.
//
// The vocabulary below is deliberately broad because "episodic" is the DEFAULT,
// and defaulting wrongly is the expensive direction: a first pass that only knew
// the FlowOS types left 2,749 `doc` rows, 838 `knowledge`, and the whole avo
// board/kickstart/radar corpus filed as dated events when they are reference
// material that never "happened" at all.
func classifyMemory(in MemoryInput) (network, memType string) {
	network, memType = in.Network, in.MemoryType
	domain, _ := in.Metadata["type"].(string)
	if memType == "" {
		memType = classifyKind(domain)
	}
	if memType == "" { // brains that store no metadata.type — infer from provenance
		memType = classifyKind(in.SourceKind)
	}
	if memType == "" {
		memType = "episodic" // a dated occurrence: post, issue, release, commit…
	}
	if network == "" {
		switch memType {
		case "semantic":
			network = "fact"
		case "procedural":
			network = "fact"
		default:
			network = "experience"
		}
	}
	// Never write a value the CHECK constraint would reject.
	if !validMemType[memType] {
		memType = "episodic"
	}
	if !validNetwork[network] {
		network = "experience"
	}
	return network, memType
}

// classifyKind maps a domain type OR a source_kind to a cognitive class, or ""
// when it recognises neither. Matching is on the leading token so families like
// "datasource:markdown" and "flowos_learning" resolve without listing every
// variant.
func classifyKind(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	for _, sep := range []string{":", "/"} { // datasource:markdown → datasource
		if i := strings.Index(s, sep); i > 0 {
			s = s[:i]
		}
	}
	s = strings.TrimPrefix(s, "flowos_")
	switch s {
	// SEMANTIC — durable descriptions and reference material. Things that ARE.
	case "venture", "person", "portfolio", "agent", "position", "canvas",
		"org-rollup", "alias", "spec", "learning", "dependency", "channel",
		"responsibility", "infra", "code", "codebase",
		"doc", "docs", "knowledge", "reference", "taxonomy", "note", "guide",
		"faq", "research", "thesis", "board", "kickstart", "radar", "design",
		"rules", "decision", "definition", "glossary", "profile", "system-note":
		return "semantic"
	// PROCEDURAL — how to do something.
	case "workflow", "playbook", "roadmap", "transition", "plan", "runbook",
		"checklist", "sop", "howto", "drill", "exercise", "procedure", "recipe":
		return "procedural"
	// EPISODIC — dated occurrences. Listed explicitly so the default stays honest.
	case "post", "issue", "goal", "release", "calendar-event", "transcript",
		"incident", "task", "approval", "pipeline", "okr", "metric", "budget",
		"activity-score", "session-topic", "harvested", "marketing",
		"git-activity", "claude-activity", "chat-session", "deployment", "item":
		return "episodic"
	}
	return ""
}

var validMemType = map[string]bool{"episodic": true, "semantic": true, "procedural": true, "working": true}
var validNetwork = map[string]bool{"fact": true, "experience": true, "observation": true, "belief": true}

// metaJSON marshals a metadata map to a JSON string for the jsonb column (nil → NULL).
func metaJSON(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return string(b)
}

// ErrNoEmbedder is returned when a path needs embeddings but no Embedder driver
// (brain-tei) is registered.
var ErrNoEmbedder = errors.New("brain: no embedder registered — install the brain-tei plugin")

// Store is the brain's data layer over togo-postgres. It acquires the *sql.DB
// and the provider drivers lazily from the kernel (so plugin boot never depends
// on ordering or on the DB being configured), mirroring the togo cache driver.
type Store struct{ k *togo.Kernel }

func newStore(k *togo.Kernel) *Store { return &Store{k: k} }

func (s *Store) db(ctx context.Context) (*sql.DB, error) { return s.k.SQL(ctx) }

// Lazy provider lookups (published by brain-tei / brain-cognee).
func (s *Store) embedder() Embedder { v, _ := s.k.Get(keyEmbedder); e, _ := v.(Embedder); return e }
func (s *Store) reranker() Reranker { v, _ := s.k.Get(keyReranker); r, _ := v.(Reranker); return r }
func (s *Store) engine() Engine     { v, _ := s.k.Get(keyEngine); e, _ := v.(Engine); return e }

// Migrate applies the embedded schema against the configured database.
func (s *Store) Migrate(ctx context.Context) error {
	db, err := s.db(ctx)
	if err != nil {
		return err
	}
	return Migrate(ctx, db)
}

// vecLit formats a float32 vector as a pgvector text literal: [a,b,c].
func vecLit(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'f', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func (s *Store) event(ctx context.Context, db *sql.DB, op, ns, agent, outcome string, memID any, ms int) {
	s.eventMeta(ctx, db, op, ns, agent, outcome, memID, ms, nil)
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// --- retain (SPEC §4.1) -------------------------------------------------------

type MemoryInput struct {
	Namespace      string
	Content        string
	SourceKind     string
	SourceRef      string
	Visibility     string  // private|team|global ("" → private)
	ImportanceHint float64 // optional caller salience flag, blended, not authoritative
	OwnerAgentID   string
	Metadata       map[string]any // free-form; stored as jsonb (type, slug, tags, …)

	// ValidAt is the EVENT time of the memory (when the thing happened), not the
	// ingest time. Nil → now(), which is right for a live observation but WRONG
	// for backfilled records: without it every imported post/goal/issue lands with
	// the same timestamp and "what shipped last week?" becomes unanswerable — the
	// store has no way to order them. Set it whenever you are importing something
	// that already has a creation date at the source.
	ValidAt *time.Time

	// Network / MemoryType let a caller state the cognitive classification
	// explicitly. Empty → derived from Metadata["type"] by classifyMemory.
	Network    string // fact | experience | observation | belief
	MemoryType string // episodic | semantic | procedural | working

	// DerivedFrom names the memories this one was derived from (a summary, a
	// consolidation, a chat answer grounded on recall). When any of them is later
	// invalidated or superseded, this memory reads as stale_source (derivations.go).
	DerivedFrom []string
	DerivedVia  string // retain (default) | chat | summary | consolidation

	// Set only by the knowledge bank's own indexing (knowledge.go). They are
	// unexported, so no JSON body can set them: fromBank lets a write use the reserved
	// kb: source_ref and the bank's source kind, and authority is the document's rank
	// (authorityRank) for the conflict preference. The text stays exactly as cut.
	fromBank  bool
	authority int
}

// UnmarshalJSON accepts BOTH camelCase and snake_case keys. The struct has no
// json tags, so Go's case-insensitive matching binds "sourceKind" but silently
// DROPS "source_kind" — which is what the zekra-agents client sends, so every
// memory an agent retained lost its provenance. Normalising here fixes that
// without breaking the camelCase callers (cmd/zekra-mcp) already in the field.
func (m *MemoryInput) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	norm := make(map[string]json.RawMessage, len(raw))
	for k, v := range raw {
		norm[strings.ToLower(strings.ReplaceAll(k, "_", ""))] = v
	}
	get := func(name string, dst any) {
		if v, ok := norm[name]; ok {
			_ = json.Unmarshal(v, dst)
		}
	}
	get("namespace", &m.Namespace)
	get("content", &m.Content)
	get("sourcekind", &m.SourceKind)
	get("sourceref", &m.SourceRef)
	get("visibility", &m.Visibility)
	get("importancehint", &m.ImportanceHint)
	get("owneragentid", &m.OwnerAgentID)
	get("metadata", &m.Metadata)
	get("validat", &m.ValidAt)
	get("network", &m.Network)
	get("memorytype", &m.MemoryType)
	get("derivedfrom", &m.DerivedFrom)
	get("derivedvia", &m.DerivedVia)
	return nil
}

type RetainResult struct {
	ID           string  `json:"id"`
	Decision     string  `json:"decision"` // add|update|invalidate|noop
	Importance   float64 `json:"importance"`
	SupersededID string  `json:"supersededId,omitempty"`
	NoteID       string  `json:"noteId,omitempty"` // the note this memory is a chunk of
	// Conflicts are the contradictions this write raised with existing memories
	// (conflicts.go). Both facts are kept unless the write itself retired one.
	Conflicts []ConflictRef `json:"conflicts,omitempty"`
	// StaleDependents counts the items derived from the memory this write retired,
	// now marked stale_source.
	StaleDependents int `json:"staleDependents,omitempty"`
}

// Retain embeds the content, runs the §4.1 write-decision against its nearest
// existing memory, and applies it: ADD a new hot episodic row, UPDATE (supersede)
// an evolved memory, INVALIDATE a retracted one, or NOOP an exact/near-duplicate.
// Importance is seeded from the hint + a novelty floor (the full salience formula
// is a Phase-2 tuning job). The write-decision logic is pure (writedecision.go);
// only the neighbor lookup needs the embedder.
//
// Provenance (derivations.go): the stored memory is linked to in.DerivedFrom,
// and when the write retires a memory (update / invalidate) whatever was derived
// from that memory is marked stale.
func (s *Store) Retain(ctx context.Context, in MemoryInput) (*RetainResult, error) {
	if err := reservedForBank(in); err != nil {
		return nil, err
	}
	res, err := s.retain(ctx, in)
	if err != nil || res == nil {
		return res, err
	}
	if len(in.DerivedFrom) == 0 && res.SupersededID == "" {
		return res, nil
	}
	db, err := s.db(ctx)
	if err != nil {
		return res, nil
	}
	if len(in.DerivedFrom) > 0 && res.ID != "" {
		if s.linkDerived(ctx, db, in.Namespace, DerivedMemory, res.ID, in.DerivedVia, in.DerivedFrom) > 0 {
			s.bumpEpoch(in.Namespace) // the new links can change what recall shows
		}
	}
	if res.SupersededID != "" && (res.Decision == "update" || res.Decision == "invalidate") {
		reason := "superseded"
		if res.Decision == "invalidate" {
			reason = "invalidated"
		}
		s.markDependentsStale(ctx, db, []string{res.SupersededID}, reason)
		// Count rather than use the stamp total: a note write runs this twice
		// (the nested chunk retain stamps first).
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM memory_derivations
			WHERE source_id = $1::uuid AND stale_at IS NOT NULL`, res.SupersededID).Scan(&res.StaleDependents)
	}
	return res, nil
}

func (s *Store) retain(ctx context.Context, in MemoryInput) (*RetainResult, error) {
	emb := s.embedder()
	if emb == nil {
		return nil, ErrNoEmbedder
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	// Attribute the write to the caller when the body didn't name an owner (MCP
	// retain never does), so "who taught the brain this" is answerable.
	if in.OwnerAgentID == "" {
		in.OwnerAgentID = activityFrom(ctx).Agent
	}
	// Secrets-first: move any API keys / passwords / .env values / connection
	// strings / private keys OUT of the content into the per-brain vault, and keep
	// only the redacted `[secret:<name>]` reference. This runs BEFORE embedding so a
	// raw secret never enters the vector index or a recall response. Best-effort —
	// on any vault error the original content is kept unchanged (nothing dropped).
	//
	// A knowledge-bank chunk skips this: the whole document was cleaned once before it
	// was cut (IngestDocument), and a chunk must stay exactly the text that was cut.
	if !in.fromBank {
		if red, names := s.captureSecrets(ctx, in.Namespace, in.Content, in.SourceRef, in.OwnerAgentID); len(names) > 0 {
			in.Content = red
			if in.Metadata == nil {
				in.Metadata = map[string]any{}
			}
			in.Metadata["hasSecrets"] = true
			in.Metadata["secrets"] = names
		}
	}
	// Every memory is a note (notes_adopt.go). A write that is not itself a note
	// chunk goes through notes: a ref belonging to an adopted document is routed
	// into that note first.
	managed := noteManaged(in)
	if managed && strings.TrimSpace(in.SourceRef) != "" {
		if res, done, err := s.retainIntoAdoptedNote(ctx, db, in); done {
			return res, err
		}
	}
	vecs, err := emb.Embed(ctx, []string{in.Content})
	if err != nil || len(vecs) == 0 {
		return nil, errors.New("brain.Retain: embed failed: " + errStr(err))
	}
	vec := vecLit(vecs[0])
	vis := in.Visibility
	if vis == "" {
		vis = "private"
	}
	imp := in.ImportanceHint
	if imp <= 0 {
		imp = 0.5
	}

	// §4.1 decision: compare against the nearest existing memory in scope.
	//
	// EXCEPT when the caller supplied a source_ref. A source_ref is an IDENTITY
	// ("db:release:42"), not a similarity hint: that row is the same record, and a
	// different row is a different record no matter how alike the text is. Running
	// the similarity heuristic on imports is lossy — backfilling FlowOS collapsed
	// 108 releases into 2 and 226 roadmaps into 43, because rows that differ only
	// by version/date embed above the 0.97 NOOP threshold. So when the ref already
	// exists we supersede exactly that row, and when it doesn't we always ADD.
	var decision, relatedID string
	var top *neighbor
	var found []foundConflict
	if strings.TrimSpace(in.SourceRef) != "" {
		var existing string
		err := db.QueryRowContext(ctx,
			`SELECT id::text FROM memories
			 WHERE namespace = $1 AND invalid_at IS NULL
			   AND (source_ref = $2 OR ($3 AND source_kind = 'note' AND metadata->>'origin_ref' = $2))
			 ORDER BY valid_at DESC LIMIT 1`, in.Namespace, in.SourceRef, managed).Scan(&existing)
		switch {
		case err == nil && existing != "":
			decision, relatedID = "update", existing
		default:
			decision = "add"
		}
	} else {
		neigh := s.nearNeighbors(ctx, db, in.Namespace, vec, conflictTopK)
		s.fillNeighborAuthority(ctx, db, in.Namespace, neigh)
		if len(neigh) > 0 {
			top = &neigh[0]
		}
		decision, relatedID = writeDecision(top, in.Content)
		// A chunk of a knowledge-bank document is the source's own text: a plain write
		// that looks like a newer version of it, or negates it, is kept beside it as a
		// memory of its own (and a conflict is raised below), never allowed to
		// supersede or retract it. Only re-ingesting the document changes a chunk.
		if top != nil && top.Bank && (decision == "update" || decision == "invalidate") {
			decision, relatedID = "add", ""
		}
		// Contradiction check against the top-k (conflicts.go). May turn an UPDATE
		// into an ADD so another author's fact is not silently overwritten.
		decision, relatedID, found = s.detectConflicts(ctx, neigh, in, decision, relatedID)
	}
	// The memory the decision relates to may be a note's chunk: then the write
	// lands on that note (a new version / a removed chunk) — see notes_adopt.go.
	var rel *memNote
	if managed && relatedID != "" {
		rel = s.noteOfMemory(ctx, db, relatedID)
	}

	// NOOP: the memory already exists — strengthen it (reconsolidation) instead of
	// storing a duplicate. No new row.
	if decision == "noop" {
		_, _ = db.ExecContext(ctx,
			`UPDATE memories SET access_count = access_count + 1, last_accessed_at = now(),
			        importance = LEAST(1.0, importance + 0.02) WHERE id = $1`, relatedID)
		s.event(ctx, db, "retain", in.Namespace, in.OwnerAgentID, "noop", relatedID, int(time.Since(start).Milliseconds()))
		res := &RetainResult{ID: relatedID, Decision: "noop", Importance: top.simImportance(imp)}
		if rel != nil {
			res.NoteID = rel.NoteID
		}
		return res, nil
	}

	// UPDATE of a note's chunk: the note gets a new version (its re-index retains
	// the new text and supersedes the old chunk). No loose row is written.
	if decision == "update" && rel != nil {
		if n, err := s.updateNoteFromRetain(ctx, rel, in); err == nil {
			s.event(ctx, db, "retain", in.Namespace, in.OwnerAgentID, "update", nil, int(time.Since(start).Milliseconds()))
			newID := s.latestNoteMemory(ctx, db, in.Namespace, n.ID, in.SourceRef)
			return &RetainResult{ID: newID, Decision: "update",
				Importance: imp, SupersededID: relatedID, NoteID: n.ID,
				Conflicts: s.recordConflicts(ctx, db, in, newID, imp, found)}, nil
		}
		// The note is gone or unreadable: fall back to a plain write (a new note).
	}
	// INVALIDATE of a note's chunk: take the text out of its note (tombstoning a
	// note left empty); the correction below becomes a note of its own.
	if decision == "invalidate" && rel != nil {
		s.retractFromNote(ctx, rel, in)
	}

	// INVALIDATE: retract the contradicted memory, and record the correction as a
	// new memory so the retraction itself is queryable.
	if decision == "invalidate" {
		_, _ = db.ExecContext(ctx, `UPDATE memories SET invalid_at = now() WHERE id = $1 AND invalid_at IS NULL`, relatedID)
	}

	// valid_at is the partition key, so the event time has to be supplied at INSERT
	// (moving a row between partitions later is expensive). NULL → now().
	var validAt any
	if in.ValidAt != nil && !in.ValidAt.IsZero() {
		validAt = *in.ValidAt
	}
	network, memType := classifyMemory(in)
	var id string
	err = db.QueryRowContext(ctx, `
		INSERT INTO memories
		  (namespace, owner_agent_id, visibility, network, memory_type, content,
		   source_kind, source_ref, embedding, importance, tier, metadata, valid_at)
		VALUES ($1,$2,$3,$11,$12,$4,$5,$6,$7::vector,$8,'hot',
		        COALESCE($9::jsonb,'{}'::jsonb), COALESCE($10::timestamptz, now()))
		RETURNING id`,
		in.Namespace, nullStr(in.OwnerAgentID), vis, in.Content,
		nullStr(in.SourceKind), nullStr(in.SourceRef), vec, imp, metaJSON(in.Metadata), validAt,
		network, memType,
	).Scan(&id)
	if err != nil {
		return nil, errors.New("brain.Retain: insert: " + err.Error())
	}

	// UPDATE: the new row supersedes the evolved one (never hard-delete — the old
	// row stays queryable, tagged with superseded_by + invalid_at).
	if decision == "update" {
		_, _ = db.ExecContext(ctx,
			`UPDATE memories SET invalid_at = now(), superseded_by = $2 WHERE id = $1 AND invalid_at IS NULL`,
			relatedID, id)
	}
	// Populate the BM25 vector best-effort: BM25 is an accelerator, not the
	// authoritative store, so a tokenizer hiccup must never fail a write (the row
	// is already committed and recallable by vector). Off the correctness path.
	_, _ = db.ExecContext(ctx,
		`UPDATE memories SET content_bm25 = tokenize($2,$3) WHERE id = $1`, id, in.Content, bm25Tokenizer())
	// Invalidate this namespace's L1 recall cache — a new memory can change results.
	s.bumpEpoch(in.Namespace)
	s.event(ctx, db, "retain", in.Namespace, in.OwnerAgentID, decision, id, int(time.Since(start).Milliseconds()))
	// Fire-and-forget graph enrichment when the cognify engine is present.
	if eng := s.engine(); eng != nil {
		go func() { _ = eng.Cognify(context.Background(), in.Namespace, id, in.Content) }()
	}
	res := &RetainResult{ID: id, Decision: decision, Importance: imp}
	res.Conflicts = s.recordConflicts(ctx, db, in, id, imp, found)
	if managed {
		// The new memory becomes a note (or a chunk of its document's note).
		res.NoteID = s.adoptRetained(ctx, db, in, id)
	}
	if decision == "update" || decision == "invalidate" {
		res.SupersededID = relatedID
	}
	return res, nil
}

// nearNeighbors returns the k nearest existing memories to the candidate
// embedding in the namespace (hot, non-invalidated), nearest first; empty if none
// / on error. Best-effort: a failure just yields a plain ADD. The first is the
// write decision's neighbour; all k feed contradiction detection.
func (s *Store) nearNeighbors(ctx context.Context, db *sql.DB, ns, vec string, k int) []neighbor {
	rows, err := db.QueryContext(ctx, `
		SELECT id::text, content, 1 - (embedding <=> $1::vector) AS sim,
		       COALESCE(owner_agent_id,''), COALESCE(source_kind,''), importance, valid_at,
		       COALESCE(source_ref,'')
		FROM memories
		WHERE namespace = $2 AND invalid_at IS NULL AND tier = 'hot' AND embedding IS NOT NULL
		ORDER BY embedding <=> $1::vector
		LIMIT $3`, vec, ns, k)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []neighbor
	for rows.Next() {
		var n neighbor
		if rows.Scan(&n.ID, &n.Content, &n.Sim, &n.Owner, &n.SourceKind, &n.Importance, &n.ValidAt, &n.Ref) == nil {
			out = append(out, n)
		}
	}
	return out
}

// simImportance blends the caller hint with the matched memory's salience on NOOP
// (a repeat sighting slightly strengthens the memory).
func (n *neighbor) simImportance(hint float64) float64 {
	if hint <= 0 {
		hint = 0.5
	}
	return hint
}

// --- recall (SPEC §4.2) -------------------------------------------------------

type RecallQuery struct {
	Namespace string `json:"namespace"`
	Query     string `json:"query"`
	Limit     int    `json:"limit"` // final N after rerank (default 8)
	// ExpandEntity turns on 1-hop spreading activation over the entity graph.
	// DEFAULT ON: a JSON body that omits the key gets true (see UnmarshalJSON).
	// It used to default to false for REST callers while only the internal chat/
	// agent paths opted in, so POST /api/brain/recall — the endpoint the MCP tools
	// and zekra-agents actually use — never touched the graph at all. Send
	// "expandEntity": false to opt out.
	ExpandEntity  bool    `json:"expandEntity"`
	MinImportance float64 `json:"minImportance"`
	// Types narrows candidates to these metadata->>'type' DOMAIN types — "post",
	// "venture", "issue" … NOT the memory_type column (which is the cognitive
	// class: episodic/semantic/procedural). Empty = no filter.
	// Use to scope recall semantically, e.g. Types=["venture","spec","goal"] when
	// the caller wants project descriptions rather than commit-count episodics.
	Types []string `json:"types,omitempty"`
	// ExcludeSourceKinds drops candidates whose source_kind is in this list. Use
	// to muffle noisy ingest streams (e.g. flowos_github_activity) that would
	// otherwise dominate the pool.
	ExcludeSourceKinds []string `json:"excludeSourceKinds,omitempty"`

	// ── Temporal (bi-temporal query surface) ──────────────────────────────────
	// Since/Until bound the EVENT time (valid_at) — "what happened last week".
	// AsOf asks what the brain believed at a moment in time: it keeps rows whose
	// validity window contains that instant, INCLUDING ones later superseded, so
	// history is queryable rather than only the current truth.
	// OrderBy "recent"/"oldest" replaces relevance ranking with time ordering,
	// which is what "the latest N feeds" actually needs — similarity alone will
	// happily hand back an April meeting for "this week".
	Since   *time.Time `json:"since,omitempty"`
	Until   *time.Time `json:"until,omitempty"`
	AsOf    *time.Time `json:"asOf,omitempty"`
	OrderBy string     `json:"orderBy,omitempty"` // ""|relevance | recent | oldest

	// IncludeStale returns memories derived from a source that has since been
	// invalidated or superseded, flagged with staleSource and at half their
	// score. By default they are left out (derivations.go).
	IncludeStale bool `json:"includeStale,omitempty"`
}

// UnmarshalJSON decodes a RecallQuery with ExpandEntity defaulting to TRUE when
// the caller omits it. Plain struct decoding gives the zero value (false), which
// silently disabled entity expansion for every REST/MCP caller.
func (q *RecallQuery) UnmarshalJSON(b []byte) error {
	type alias RecallQuery // avoid recursing into this method
	tmp := struct {
		ExpandEntity *bool `json:"expandEntity"`
		*alias
	}{alias: (*alias)(q)}
	if err := json.Unmarshal(b, &tmp); err != nil {
		return err
	}
	q.ExpandEntity = tmp.ExpandEntity == nil || *tmp.ExpandEntity
	return nil
}

type Recalled struct {
	ID         string    `json:"id"`
	Namespace  string    `json:"namespace,omitempty"` // set by cross-brain SearchAll
	Content    string    `json:"content"`
	Score      float64   `json:"score"`
	Network    string    `json:"network"`
	MemoryType string    `json:"memoryType"`
	SourceKind string    `json:"sourceKind"`
	SourceRef  string    `json:"sourceRef"`
	Importance float64   `json:"importance"`
	ValidAt    time.Time `json:"validAt"`
	ViaEntity  string    `json:"viaEntity,omitempty"`
	// Conflicts are this memory's unresolved contradictions (conflicts.go).
	Conflicts []ConflictRef `json:"conflicts,omitempty"`
	// StaleSource lists the retired sources behind a derived memory. Only set when
	// the caller asked for stale results (includeStale).
	StaleSource []StaleRef `json:"staleSource,omitempty"`
	// Citation is where a knowledge-bank chunk came from: the document, the chunk
	// number, character offsets and the exact quote (knowledge.go). Only set when the
	// hit is a verified chunk of a live document.
	Citation *Citation `json:"citation,omitempty"`
}

// Recall runs scoped dense retrieval on the hot tier, then reranks (when a
// Reranker is present). BM25 fusion (vchord_bm25) is an additive enhancement over
// this vector path — see bm25 notes in schema.sql. N1: no inline LLM, no cold tier.
func (s *Store) Recall(ctx context.Context, q RecallQuery) ([]Recalled, error) {
	emb := s.embedder()
	if emb == nil {
		return nil, ErrNoEmbedder
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	if q.Limit <= 0 {
		q.Limit = 8
	}
	start := time.Now()
	// L1 cache-aside (SPEC §2.1): serve identical repeated recalls without an embed
	// call or a DB hit. Checked before embedding so a hit is genuinely cheap. Keyed
	// by the namespace epoch so any retain in the namespace invalidates it.
	ckey := recallCacheKey(q, s.nsEpoch(q.Namespace))
	if hit, ok := s.getCachedRecall(ckey); ok {
		outcome := "hit"
		if len(hit) == 0 {
			outcome = "empty" // a cached miss is still a miss
		}
		meta := recallMeta(q.Query, hit)
		meta["cached"] = true
		s.eventMeta(ctx, db, "recall", q.Namespace, "", outcome, nil, int(time.Since(start).Milliseconds()), meta)
		return hit, nil
	}
	vecs, err := emb.Embed(ctx, []string{q.Query})
	if err != nil || len(vecs) == 0 {
		return nil, errors.New("brain.Recall: embed failed: " + errStr(err))
	}
	// Hybrid candidate pool: dense vector + multilingual BM25 fused with RRF
	// (recallSQL). If the BM25 layer is absent this errors on content_bm25 /
	// to_bm25query, so transparently fall back to the vector-only query — recall
	// still works, just without lexical fusion. Pull a wide pool; rerank narrows it.
	const poolSize = 40
	vec := vecLit(vecs[0])
	sqlHybrid, argsHybrid := buildFilteredRecallSQL(recallSQL, 6, q.Types, q.ExcludeSourceKinds, &q)
	hybridArgs := append([]any{vec, q.Namespace, q.Query, poolSize, q.MinImportance, bm25Tokenizer()}, argsHybrid...)
	pool, err := s.recallPool(ctx, db, sqlHybrid, hybridArgs...)
	if err != nil {
		sqlVec, argsVec := buildFilteredRecallSQL(recallVecSQL, 4, q.Types, q.ExcludeSourceKinds, &q)
		vecArgs := append([]any{vec, q.Namespace, poolSize, q.MinImportance}, argsVec...)
		pool, err = s.recallPool(ctx, db, sqlVec, vecArgs...)
		if err != nil {
			return nil, errors.New("brain.Recall: query: " + err.Error())
		}
	}
	// Rerank the head of the pool with the cross-encoder when available.
	headN := 0
	if rr := s.reranker(); rr != nil && len(pool) > 1 {
		headN = rerankHead(ctx, rr, q.Query, pool)
	}
	// Knowledge banks (knowledge.go): chunks of a higher-authority document rank a
	// little higher and win ties. Free for a pool without bank chunks.
	docs := s.bankHits(ctx, db, q.Namespace, pool)
	pool = applyAuthority(pool, docs, headN)
	// Leave out (or flag) memories derived from a retired source, before the cut so
	// the limit is still filled with fresh ones.
	pool = s.applyStale(ctx, db, pool, q)
	if len(pool) > q.Limit {
		pool = pool[:q.Limit]
	}
	// 1-hop spreading activation (SPEC §4.2): pull memories that share an entity
	// with the top results, tagged via_entity. DB-only; a no-op until Cognee has
	// populated the entity graph (brain-cognee). Default-on per the tool contract.
	if q.ExpandEntity && len(pool) > 0 {
		if extra := s.expandEntities(ctx, db, q.Namespace, pool, maxExpand(q.Limit)); len(extra) > 0 {
			// The expansion query does not carry the caller's filters, so it would
			// happily append memories from OUTSIDE the requested window — asking for
			// "last week" and receiving April rows, which defeats the whole point of
			// the temporal params. Post-filter here rather than splicing predicates
			// into that query: its predicates are m.-qualified with different arg
			// numbering, so the buildFilteredRecallSQL anchor would mis-splice.
			pool = append(pool, s.applyStale(ctx, db, filterTemporal(extra, q), q)...)
		}
	}
	// Time ordering, when the caller asked for it. Applied AFTER rerank so the
	// semantic pass still chooses WHICH memories are relevant and the clock only
	// decides the order — "the latest 5 posts about X", not "5 arbitrary recent rows".
	switch strings.ToLower(q.OrderBy) {
	case "recent":
		sortByValidAt(pool, true)
	case "oldest":
		sortByValidAt(pool, false)
	}
	// Bump access stats for what we surfaced (best-effort) + emit the event.
	for _, r := range pool {
		_, _ = db.ExecContext(ctx,
			`UPDATE memories SET access_count = access_count + 1, last_accessed_at = now() WHERE id = $1`, r.ID)
	}
	outcome := "hit"
	if len(pool) == 0 {
		outcome = "empty"
		// A miss: record it as a knowledge gap the operator can index later.
		s.recordGap(ctx, db, q.Namespace, q.Query)
	}
	// Cite the bank chunks that made the cut (entity expansion may have added some),
	// then flag contradictions (and rank the less credible side lower) before caching:
	// resolving a conflict bumps the epoch, so the cache never serves a stale flag.
	pool = s.attachCitations(ctx, db, q.Namespace, pool, docs)
	pool = s.attachConflicts(ctx, db, pool)
	// Populate L1 for subsequent identical recalls (best-effort; TTL-bounded).
	s.putCachedRecall(ckey, pool)
	s.eventMeta(ctx, db, "recall", q.Namespace, "", outcome, nil, int(time.Since(start).Milliseconds()), recallMeta(q.Query, pool))
	return pool, nil
}

// filterTemporal drops rows outside the query's event-time window. Used for the
// 1-hop expansion results, which come from a query that knows nothing about the
// caller's Since/Until/AsOf and would otherwise smuggle out-of-window memories
// into an answer the caller explicitly time-boxed.
func filterTemporal(rs []Recalled, q RecallQuery) []Recalled {
	if q.Since == nil && q.Until == nil && q.AsOf == nil {
		return rs
	}
	out := rs[:0:0]
	for _, r := range rs {
		if q.Since != nil && r.ValidAt.Before(*q.Since) {
			continue
		}
		if q.Until != nil && r.ValidAt.After(*q.Until) {
			continue
		}
		if q.AsOf != nil && r.ValidAt.After(*q.AsOf) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// sortByValidAt orders results by event time (newest first when desc).
func sortByValidAt(rs []Recalled, desc bool) {
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0; j-- {
			newer := rs[j].ValidAt.After(rs[j-1].ValidAt)
			if (desc && !newer) || (!desc && newer) {
				break
			}
			rs[j], rs[j-1] = rs[j-1], rs[j]
		}
	}
}

// maxExpand budgets 1-hop neighbors relative to the primary result count.
func maxExpand(limit int) int {
	n := limit / 2
	if n < 2 {
		n = 2
	}
	return n
}

// expandEntities returns up to `budget` memories that share an entity with any of
// the seed results (1-hop), scoped to the namespace/hot tier and excluding seeds.
// via_entity names the linking entity. Passes seed ids as a comma-joined string
// cast to uuid[] so it works over database/sql without a driver-specific array.
func (s *Store) expandEntities(ctx context.Context, db *sql.DB, ns string, seed []Recalled, budget int) []Recalled {
	if budget <= 0 || len(seed) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(seed))
	ids := make([]string, 0, len(seed))
	for _, r := range seed {
		seen[r.ID] = true
		ids = append(ids, r.ID)
	}
	rows, err := db.QueryContext(ctx, `
		SELECT DISTINCT ON (m.id)
		       m.id::text, m.content, m.network, m.memory_type, COALESCE(m.source_kind,''),
		       COALESCE(m.source_ref,''), m.importance, m.valid_at, e.name
		FROM memory_entities seed_me
		JOIN memory_entities nb_me ON nb_me.entity_id = seed_me.entity_id
		     AND nb_me.memory_id <> seed_me.memory_id
		JOIN entities  e ON e.id = seed_me.entity_id
		JOIN memories  m ON m.id = nb_me.memory_id
		WHERE seed_me.memory_id = ANY(string_to_array($1, ',')::uuid[])
		      AND m.namespace = $2 AND m.invalid_at IS NULL AND m.tier = 'hot'
		LIMIT $3`, strings.Join(ids, ","), ns, budget)
	if err != nil {
		return nil // entity tables absent / not populated → silently skip
	}
	defer rows.Close()
	out := []Recalled{}
	for rows.Next() {
		var r Recalled
		var via string
		if err := rows.Scan(&r.ID, &r.Content, &r.Network, &r.MemoryType, &r.SourceKind,
			&r.SourceRef, &r.Importance, &r.ValidAt, &via); err != nil {
			continue
		}
		if seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		r.ViaEntity = via
		r.Score = 0.05 + 0.15*r.Importance // ranks below primary hits
		out = append(out, r)
	}
	return out
}

// recallPool runs a candidate query (recallSQL or recallVecSQL) and scans the
// standard Recalled column set. Both queries share the same projection.
// It runs inside a read-only transaction so `SET LOCAL hnsw.ef_search` applies
// to this query alone (see hnswEFSearch: without it the ANN candidate list is
// gutted by the invalid_at/tier post-filter and recall silently returns few or
// zero rows) and is reverted on commit — no pooled connection is left mutated.
func (s *Store) recallPool(ctx context.Context, db *sql.DB, query string, args ...any) ([]Recalled, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // read-only tx: rollback is the normal exit
	// Best-effort: a Postgres without pgvector's GUC just errors here and the
	// query still runs (this only affects candidate depth, never correctness).
	_, _ = tx.ExecContext(ctx, "SET LOCAL hnsw.ef_search = "+strconv.Itoa(hnswEFSearch()))
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pool := []Recalled{}
	for rows.Next() {
		var r Recalled
		if err := rows.Scan(&r.ID, &r.Content, &r.Network, &r.MemoryType, &r.SourceKind,
			&r.SourceRef, &r.Importance, &r.ValidAt, &r.Score); err == nil {
			pool = append(pool, r)
		}
	}
	return pool, rows.Err()
}

func sortByScoreDesc(rs []Recalled) {
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0 && rs[j].Score > rs[j-1].Score; j-- {
			rs[j], rs[j-1] = rs[j-1], rs[j]
		}
	}
}

func errStr(err error) string {
	if err == nil {
		return "empty embedding result"
	}
	return err.Error()
}

// buildFilteredRecallSQL splices optional type / exclude-source-kind filters
// into the base recallSQL / recallVecSQL, returning the modified SQL and the
// extra args to append after the base positional args. baseArgCount is the
// number of positional args the base SQL already consumes ($1..$baseArgCount);
// new filters get $baseArgCount+1 onwards.
//
// Type filter targets metadata->>'type' — the JSON field set by ingest (person,
// venture, goal, spec, …) that admin.go's brain_details also groups on. NOT the
// enum memory_type column (which is episodic/semantic/procedural — too coarse
// to distinguish a person memory from a git-activity one).
//
// Filters are injected into every CTE that scans memories, so pre-rerank
// candidates are already narrowed. Zero-cost when both filters are empty.
func buildFilteredRecallSQL(base string, baseArgCount int, types, exclude []string, q *RecallQuery) (string, []any) {
	temporal := q != nil && (q.Since != nil || q.Until != nil || q.AsOf != nil)
	if len(types) == 0 && len(exclude) == 0 && !temporal {
		return base, nil
	}
	var extraArgs []any
	next := baseArgCount + 1
	injection := ""
	if len(types) > 0 {
		phs := make([]string, len(types))
		for i, t := range types {
			phs[i] = fmt.Sprintf("$%d", next)
			extraArgs = append(extraArgs, t)
			next++
		}
		injection += " AND COALESCE(NULLIF(metadata->>'type',''),'item') IN (" + strings.Join(phs, ",") + ")"
	}
	if len(exclude) > 0 {
		phs := make([]string, len(exclude))
		for i, s := range exclude {
			phs[i] = fmt.Sprintf("$%d", next)
			extraArgs = append(extraArgs, s)
			next++
		}
		injection += " AND COALESCE(source_kind,'') NOT IN (" + strings.Join(phs, ",") + ")"
	}
	if temporal {
		if q.Since != nil {
			injection += fmt.Sprintf(" AND valid_at >= $%d", next)
			extraArgs = append(extraArgs, *q.Since)
			next++
		}
		if q.Until != nil {
			injection += fmt.Sprintf(" AND valid_at <= $%d", next)
			extraArgs = append(extraArgs, *q.Until)
			next++
		}
		if q.AsOf != nil {
			// Point-in-time: what the brain held true at that instant. Deliberately
			// admits rows since superseded — the base SQL's `invalid_at IS NULL`
			// only ever shows CURRENT truth, which cannot answer "as of March".
			injection += fmt.Sprintf(" AND valid_at <= $%d AND (invalid_at IS NULL OR invalid_at > $%d)", next, next)
			extraArgs = append(extraArgs, *q.AsOf)
			next++
		}
	}
	anchor := "tier = 'hot'"
	out := strings.ReplaceAll(base, anchor, anchor+injection)
	if q != nil && q.AsOf != nil {
		// Relax the hard-coded current-truth predicate so the AsOf window governs.
		out = strings.ReplaceAll(out, "invalid_at IS NULL AND tier = 'hot'", "tier = 'hot'")
		out = strings.ReplaceAll(out, "invalid_at IS NULL AND tier='hot'", "tier='hot'")
	}
	return out, extraArgs
}

// rerankMaxDocs is TEI's default --max-client-batch-size. Sending more gets an
// HTTP 413, which Recall used to swallow — so any brain big enough to fill the
// 40-row pool silently lost reranking altogether.
const rerankMaxDocs = 32

// rerankBudget bounds how long Recall waits for the cross-encoder.
//
// Measured on production (a 24-core CPU host, bge-reranker-v2-m3 on CPU, 2026-09-23):
// ~2.2s per document regardless of batching — 40 docs took 87–124s whether sent
// as one request, 40 singles, or parallel batches, because the CPU is the limit.
// Waiting for that turned every recall into a 30s+ call that MCP clients timed
// out on. Past the budget the RRF order (vector + BM25) is kept, which is still
// a good ranking; rerank is a refinement, not a requirement.
//
// BRAIN_RERANK_TIMEOUT (a Go duration, e.g. "8s") tunes it; "0" disables
// reranking entirely.
func rerankBudget() time.Duration {
	if v := strings.TrimSpace(os.Getenv("BRAIN_RERANK_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 4 * time.Second
}

// rerankHead reranks the head of pool, in place: at most rerankMaxDocs, and no
// more than rerankGov says the cross-encoder can finish inside the budget. The
// head is RRF-ordered already, so it holds the likeliest answers; the tail keeps
// its RRF order after the reranked head. On a timeout, an error, or a reranker
// too slow to use, the pool is left exactly as it was. It returns how many leading
// hits carry a reranker score (0 = none): their scores are on another scale than
// the tail's, so a caller adjusting scores (applyAuthority) treats the two parts
// separately.
func rerankHead(ctx context.Context, rr Reranker, query string, pool []Recalled) int {
	budget := rerankBudget()
	if budget == 0 || len(pool) < 2 {
		return 0
	}
	g := rerankGov
	n, probe := g.plan(min(len(pool), rerankMaxDocs))
	if probe {
		// Re-measure off the request path: the caller keeps the RRF order.
		docs := []string{pool[0].Content, pool[1].Content}
		go func() {
			defer g.probeDone()
			g.timedRerank(context.Background(), rr, query, docs, budget)
		}()
	}
	if n < 2 {
		return 0
	}
	head := pool[:n]
	docs := make([]string, len(head))
	for i := range head {
		docs[i] = head[i].Content
	}
	scores, ok := g.timedRerank(ctx, rr, query, docs, budget)
	if !ok {
		return 0
	}
	for i := range head {
		head[i].Score = scores[i]
	}
	sortByScoreDesc(head)
	return n
}
