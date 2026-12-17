package brain

// The learning layer: typed experiences, and mental models consolidated from them.
// The pure half (kinds, grouping, the text of a model) is learning_consolidate.go.
//
// Credit: Hindsight (https://github.com/hindsightai/hindsight, MIT) separates what an
// agent EXPERIENCED from what it knows about the world, consolidates experiences into
// evidence-backed beliefs, and keeps standing "mental models" the agent reads instead
// of rediscovering them. This is Zekra's own implementation of that idea on its own
// write pipeline (docs/learning.md).
//
//   - An experience is a memory (network "experience") with a kind, a subject, what
//     happened and the lesson. RecordExperience is the typed way to write one.
//   - A mental model is a named question over a scope of experiences. Reflect writes its
//     answer as ONE memory (network "belief", source_ref "mental_model:<name>") derived
//     from the experiences it was built from, so recall returns it like any memory, a
//     refresh supersedes the old text, and forgetting a source experience marks it stale.
//   - The text is written by a Reflector when one is registered (a language model, the
//     only part that costs money, never required) and otherwise by extractiveReflect.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// Reflector writes the text of a mental model. Optional: without one the brain uses
// the deterministic extractive writer. A reflector that fails costs nothing: Reflect
// falls back to the extractive text.
type Reflector interface {
	// Reflect returns the model's text. previous is the text it replaces ("" the first time).
	Reflect(ctx context.Context, req ReflectRequest) (string, error)
	// Name labels the engine in the model's state ("claude-haiku", …).
	Name() string
}

// ReflectRequest is what a Reflector is asked.
type ReflectRequest struct {
	Namespace   string
	Name        string
	Question    string
	Previous    string
	Experiences []Experience
}

func (s *Store) reflector() Reflector { v, _ := s.k.Get(keyReflector); r, _ := v.(Reflector); return r }

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidInput, fmt.Sprintf(format, a...))
}

// ---- experiences -----------------------------------------------------------------

// ExperienceInput is one thing that happened to the agent.
type ExperienceInput struct {
	Namespace    string
	Kind         string            // one of ExperienceKinds
	Subject      string            // what it was about: a tool name, a topic, a task type
	Summary      string            // what happened
	Lesson       string            // what to do differently / keep doing (optional but it is the point)
	Outcome      string            // "", failed, succeeded, corrected or partial
	Evidence     map[string]string // a few short facts (an error code, the user's exact words); secrets are redacted
	Session      string            // the session / run id it happened in
	Ref          string            // optional idempotency key: the same ref again replaces the experience
	OwnerAgentID string
	OccurredAt   *time.Time
}

// ExperienceResult is what RecordExperience answers.
type ExperienceResult struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Decision string `json:"decision"`
	// ModelsToRefresh counts the mental models whose scope this experience falls in:
	// they read the new experience after the next Reflect.
	ModelsToRefresh int `json:"modelsToRefresh"`
}

var experienceOutcomes = map[string]bool{"": true, "failed": true, "succeeded": true, "corrected": true, "partial": true}

// RecordExperience stores one typed experience through the normal write pipeline
// (secrets are moved to the vault, the text is embedded and searchable).
func (s *Store) RecordExperience(ctx context.Context, in ExperienceInput) (*ExperienceResult, error) {
	in.Namespace = strings.TrimSpace(in.Namespace)
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	in.Outcome = strings.ToLower(strings.TrimSpace(in.Outcome))
	switch {
	case in.Namespace == "":
		return nil, invalid("namespace is required")
	case !validExperienceKind(in.Kind):
		return nil, invalid("kind must be one of %s", strings.Join(ExperienceKinds, ", "))
	case !experienceOutcomes[in.Outcome]:
		return nil, invalid("outcome must be empty, failed, succeeded, corrected or partial")
	}
	subject := learnText(in.Subject, maxSubjectRunes)
	summary := learnText(in.Summary, maxFieldRunes)
	lesson := learnText(in.Lesson, maxFieldRunes)
	if subject == "" || summary == "" {
		return nil, invalid("subject and summary are required")
	}
	// What is stored in metadata (and read back by Reflect) is redacted here as well: the
	// write pipeline redacts the CONTENT, and metadata is not scanned there.
	subject, _ = extractSecrets(subject)
	summary, _ = extractSecrets(summary)
	lesson, _ = extractSecrets(lesson)
	evidence := map[string]string{}
	keys := make([]string, 0, len(in.Evidence))
	for k := range in.Evidence {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var ev []string
	for _, k := range keys {
		if len(evidence) == 8 {
			break
		}
		ck, v := learnText(k, 40), learnText(in.Evidence[k], 300)
		if ck == "" || v == "" {
			continue
		}
		v, _ = extractSecrets(v)
		evidence[ck] = v
		ev = append(ev, ck+"="+v)
	}
	content := experienceContent(in.Kind, subject, summary, lesson, in.Outcome)
	if len(ev) > 0 {
		content += " Evidence: " + strings.Join(ev, "; ")
	}

	ref := learnText(in.Ref, 120)
	if ref == "" {
		b := make([]byte, 12)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		ref = hex.EncodeToString(b)
	}
	meta := map[string]any{
		"type": "experience", "experience_kind": in.Kind, "subject": subject, "summary": summary,
	}
	if lesson != "" {
		meta["lesson"] = lesson
	}
	if in.Outcome != "" {
		meta["outcome"] = in.Outcome
	}
	if s := learnText(in.Session, 120); s != "" {
		meta["session"] = s
	}
	if len(evidence) > 0 {
		meta["evidence"] = evidence
	}
	// A source_ref is an identity, not a similarity hint (see retain): two failures that
	// read alike are still two experiences, and counting them is what a model is for.
	res, err := s.Retain(ctx, MemoryInput{
		Namespace: in.Namespace, Content: content, SourceKind: "experience", SourceRef: "experience:" + ref,
		Visibility: "private", ImportanceHint: expImportance[in.Kind], OwnerAgentID: in.OwnerAgentID,
		Metadata: meta, ValidAt: in.OccurredAt, Network: "experience", MemoryType: "episodic",
	})
	if err != nil {
		return nil, err
	}
	out := &ExperienceResult{ID: res.ID, Kind: in.Kind, Decision: res.Decision}
	if models, err := s.ListMentalModels(ctx, in.Namespace); err == nil {
		for _, m := range models {
			if m.inScope(in.Kind, subject) {
				out.ModelsToRefresh++
			}
		}
	}
	return out, nil
}

// ExperienceFilter selects experiences.
type ExperienceFilter struct {
	Namespace string
	Kinds     []string
	Subjects  []string // case-insensitive
	Since     *time.Time
	Limit     int // default 50, max maxExperiencesPerReflect
}

// ListExperiences returns the live experiences of a brain, newest first.
func (s *Store) ListExperiences(ctx context.Context, f ExperienceFilter) ([]Experience, error) {
	if strings.TrimSpace(f.Namespace) == "" {
		return nil, invalid("namespace is required")
	}
	for _, k := range f.Kinds {
		if !validExperienceKind(k) {
			return nil, invalid("kind must be one of %s", strings.Join(ExperienceKinds, ", "))
		}
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > maxExperiencesPerReflect {
		f.Limit = maxExperiencesPerReflect
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	subjects := make([]string, 0, len(f.Subjects))
	for _, s := range f.Subjects {
		if k := subjectKey(s); k != "" {
			subjects = append(subjects, k)
		}
	}
	var since any
	if f.Since != nil {
		since = *f.Since
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id::text, metadata, valid_at, COALESCE(owner_agent_id,'')
		  FROM memories
		 WHERE namespace = $1 AND network = 'experience' AND invalid_at IS NULL
		   AND metadata->>'type' = 'experience'
		   AND (cardinality(COALESCE($2::text[], '{}')) = 0 OR metadata->>'experience_kind' = ANY($2))
		   AND (cardinality(COALESCE($3::text[], '{}')) = 0 OR lower(regexp_replace(btrim(metadata->>'subject'), '\s+', ' ', 'g')) = ANY($3))
		   AND ($4::timestamptz IS NULL OR valid_at >= $4)
		 ORDER BY valid_at DESC, id
		 LIMIT $5`, f.Namespace, stringArray(f.Kinds), stringArray(subjects), since, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Experience
	for rows.Next() {
		var e Experience
		var meta []byte
		if err := rows.Scan(&e.ID, &meta, &e.At, &e.Agent); err != nil {
			return nil, err
		}
		var m struct {
			Kind     string         `json:"experience_kind"`
			Subject  string         `json:"subject"`
			Summary  string         `json:"summary"`
			Lesson   string         `json:"lesson"`
			Outcome  string         `json:"outcome"`
			Session  string         `json:"session"`
			Evidence map[string]any `json:"evidence"`
		}
		if json.Unmarshal(meta, &m) != nil {
			continue
		}
		e.Kind, e.Subject, e.Summary, e.Lesson, e.Outcome, e.Session, e.Evidence = m.Kind, m.Subject, m.Summary, m.Lesson, m.Outcome, m.Session, m.Evidence
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- mental models ---------------------------------------------------------------

// MentalModel is a model's definition and refresh state. Content is filled by GetMentalModel.
type MentalModel struct {
	ID          string     `json:"id"`
	Namespace   string     `json:"namespace"`
	Name        string     `json:"name"`
	Question    string     `json:"question"`
	Kinds       []string   `json:"kinds"`
	Subjects    []string   `json:"subjects"`
	MemoryID    string     `json:"memoryId,omitempty"`
	Version     int        `json:"version"`
	SourceCount int        `json:"sourceCount"`
	Engine      string     `json:"engine,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	RefreshedAt *time.Time `json:"refreshedAt,omitempty"`
	// Pending counts the experiences in scope recorded since the last refresh.
	Pending int    `json:"pending"`
	Content string `json:"content,omitempty"`
	hash    string
}

// inScope reports whether an experience of this kind and subject is in the model's scope.
func (m *MentalModel) inScope(kind, subject string) bool {
	if len(m.Kinds) > 0 && !containsFold(m.Kinds, kind) {
		return false
	}
	if len(m.Subjects) > 0 {
		k := subjectKey(subject)
		found := false
		for _, s := range m.Subjects {
			if subjectKey(s) == k {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// MentalModelInput defines (or re-defines) a model. Re-defining keeps its text and version.
type MentalModelInput struct {
	Namespace string
	Name      string
	Question  string
	Kinds     []string
	Subjects  []string
	CreatedBy string
}

// DefineMentalModel creates a mental model, or changes the question and scope of an existing one.
func (s *Store) DefineMentalModel(ctx context.Context, in MentalModelInput) (*MentalModel, error) {
	in.Namespace = strings.TrimSpace(in.Namespace)
	in.Name = strings.ToLower(strings.TrimSpace(in.Name))
	if in.Namespace == "" {
		return nil, invalid("namespace is required")
	}
	if !modelNameRE.MatchString(in.Name) {
		return nil, invalid("name is a slug: lower-case letters, digits, - and _, 1 to 64 characters, starting with a letter or digit")
	}
	kinds := cleanList(in.Kinds, len(ExperienceKinds))
	for i, k := range kinds {
		kinds[i] = strings.ToLower(k)
		if !validExperienceKind(kinds[i]) {
			return nil, invalid("kinds: %q is not one of %s", k, strings.Join(ExperienceKinds, ", "))
		}
	}
	subjects := cleanList(in.Subjects, 50)
	question := learnText(in.Question, maxFieldRunes)
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO public.mental_models (namespace, name, question, kinds, subjects, created_by)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (namespace, name) DO UPDATE
		   SET question = EXCLUDED.question, kinds = EXCLUDED.kinds, subjects = EXCLUDED.subjects`,
		in.Namespace, in.Name, question, stringArray(kinds), stringArray(subjects), nullStr(in.CreatedBy)); err != nil {
		return nil, err
	}
	return s.GetMentalModel(ctx, in.Namespace, in.Name)
}

const mentalModelCols = `mm.id::text, mm.namespace, mm.name, mm.question, mm.kinds, mm.subjects,
	COALESCE(mm.memory_id::text,''), COALESCE(mm.content_hash,''), mm.content, mm.version, mm.source_count, mm.engine, mm.created_at, mm.refreshed_at,
	(SELECT count(*) FROM memories e
	  WHERE e.namespace = mm.namespace AND e.network = 'experience' AND e.invalid_at IS NULL AND e.metadata->>'type' = 'experience'
	    AND (cardinality(mm.kinds) = 0 OR e.metadata->>'experience_kind' = ANY(mm.kinds))
	    AND (cardinality(mm.subjects) = 0 OR lower(regexp_replace(btrim(e.metadata->>'subject'), '\s+', ' ', 'g')) = ANY(
	          SELECT lower(regexp_replace(btrim(x), '\s+', ' ', 'g')) FROM unnest(mm.subjects) x))
	    AND (mm.refreshed_at IS NULL OR e.ingested_at > mm.refreshed_at))`

func scanMentalModel(sc interface{ Scan(...any) error }) (*MentalModel, error) {
	var m MentalModel
	var kinds, subjects stringArray
	var refreshed sql.NullTime
	if err := sc.Scan(&m.ID, &m.Namespace, &m.Name, &m.Question, &kinds, &subjects, &m.MemoryID, &m.hash, &m.Content,
		&m.Version, &m.SourceCount, &m.Engine, &m.CreatedAt, &refreshed, &m.Pending); err != nil {
		return nil, err
	}
	m.Kinds, m.Subjects = []string(kinds), []string(subjects)
	if m.Kinds == nil {
		m.Kinds = []string{}
	}
	if m.Subjects == nil {
		m.Subjects = []string{}
	}
	if refreshed.Valid {
		t := refreshed.Time
		m.RefreshedAt = &t
	}
	return &m, nil
}

// ListMentalModels lists a brain's models (without their text), by name.
func (s *Store) ListMentalModels(ctx context.Context, ns string) ([]MentalModel, error) {
	if strings.TrimSpace(ns) == "" {
		return nil, invalid("namespace is required")
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT `+mentalModelCols+` FROM public.mental_models mm WHERE mm.namespace = $1 ORDER BY mm.name`, ns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MentalModel{}
	for rows.Next() {
		m, err := scanMentalModel(rows)
		if err != nil {
			return nil, err
		}
		m.Content = "" // the list carries no texts
		out = append(out, *m)
	}
	return out, rows.Err()
}

// GetMentalModel returns one model with its current text (a database read, no retrieval and no
// model call). ErrNotFound when there is none.
func (s *Store) GetMentalModel(ctx context.Context, ns, name string) (*MentalModel, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if strings.TrimSpace(ns) == "" || name == "" {
		return nil, invalid("namespace and name are required")
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	m, err := scanMentalModel(db.QueryRowContext(ctx, `SELECT `+mentalModelCols+` FROM public.mental_models mm WHERE mm.namespace = $1 AND mm.name = $2`, ns, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

// DeleteMentalModel removes a model and retires its memory (the memory row stays, invalidated,
// like every forgotten memory). ErrNotFound when there is none.
func (s *Store) DeleteMentalModel(ctx context.Context, ns, name string) error {
	m, err := s.GetMentalModel(ctx, ns, name)
	if err != nil {
		return err
	}
	db, err := s.db(ctx)
	if err != nil {
		return err
	}
	for _, id := range s.modelMemories(ctx, db, ns, m.MemoryID) {
		if _, err := s.Forget(ctx, ns, id, "mental model deleted"); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	_, err = db.ExecContext(ctx, `DELETE FROM public.mental_models WHERE namespace = $1 AND name = $2`, ns, m.Name)
	return err
}

// ReflectResult is what one Reflect did to one model.
type ReflectResult struct {
	Name        string `json:"name"`
	Changed     bool   `json:"changed"`
	Reason      string `json:"reason,omitempty"` // when not changed: no_experiences | unchanged
	Version     int    `json:"version"`
	MemoryID    string `json:"memoryId,omitempty"`
	SourceCount int    `json:"sourceCount"`
	Engine      string `json:"engine,omitempty"`
}

// Reflect rebuilds one mental model (name != "") or all of a brain's models from the
// experiences in their scope. The model's memory is superseded only when the text
// changed, so a brain with nothing new does not churn its memories.
func (s *Store) Reflect(ctx context.Context, ns, name, agent string) ([]ReflectResult, error) {
	var models []MentalModel
	if strings.TrimSpace(name) != "" {
		m, err := s.GetMentalModel(ctx, ns, name)
		if err != nil {
			return nil, err
		}
		models = []MentalModel{*m}
	} else {
		all, err := s.ListMentalModels(ctx, ns)
		if err != nil {
			return nil, err
		}
		for _, l := range all {
			full, err := s.GetMentalModel(ctx, ns, l.Name)
			if err != nil {
				return nil, err
			}
			models = append(models, *full)
		}
	}
	out := make([]ReflectResult, 0, len(models))
	for i := range models {
		r, err := s.reflectOne(ctx, &models[i], agent)
		if err != nil {
			return out, fmt.Errorf("mental model %q: %w", models[i].Name, err)
		}
		out = append(out, *r)
	}
	return out, nil
}

func (s *Store) reflectOne(ctx context.Context, m *MentalModel, agent string) (*ReflectResult, error) {
	res := &ReflectResult{Name: m.Name, Version: m.Version, MemoryID: m.MemoryID, SourceCount: m.SourceCount, Engine: m.Engine}
	exps, err := s.ListExperiences(ctx, ExperienceFilter{Namespace: m.Namespace, Kinds: m.Kinds, Subjects: m.Subjects, Limit: maxExperiencesPerReflect})
	if err != nil {
		return nil, err
	}
	if len(exps) == 0 {
		res.Reason = "no_experiences"
		return res, nil
	}
	prev := m.Content // so a Reflector refines rather than rewrites
	var text, engine string
	if rf := s.reflector(); rf != nil {
		t, rerr := rf.Reflect(ctx, ReflectRequest{Namespace: m.Namespace, Name: m.Name, Question: m.Question, Previous: prev, Experiences: exps})
		if rerr == nil && strings.TrimSpace(t) != "" {
			text, engine = strings.TrimSpace(t), rf.Name()
		} else {
			slog.Warn("brain: reflector failed, using the extractive text", "namespace", m.Namespace, "model", m.Name, "error", errStr(rerr))
		}
	}
	if text == "" {
		text, _ = extractiveReflect(m.Name, m.Question, exps, time.Now())
		engine = "extractive"
	}
	hash := modelHash(text)
	res.SourceCount, res.Engine = len(exps), engine
	if hash == m.hash && m.MemoryID != "" {
		res.Reason = "unchanged"
		return res, nil
	}
	ids := make([]string, 0, maxModelSources)
	for _, e := range exps {
		if len(ids) == maxModelSources {
			break
		}
		ids = append(ids, e.ID)
	}
	rr, err := s.Retain(ctx, MemoryInput{
		Namespace: m.Namespace, Content: text, SourceKind: "reflect", SourceRef: modelSourceRef(m.Name),
		Visibility: "private", ImportanceHint: 0.8, OwnerAgentID: agent, Network: "belief", MemoryType: "procedural",
		Metadata: map[string]any{"type": "mental_model", "model_id": m.ID, "model_name": m.Name,
			"version": m.Version + 1, "source_count": len(exps), "engine": engine},
		DerivedFrom: ids, DerivedVia: "consolidation",
	})
	if err != nil {
		return nil, err
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	// The platform keeps every memory as a note chunk, and a refresh goes through the
	// note's update path: the live memory is a chunk that carries none of the metadata
	// or derivations of this write. Point the model at the note's first live chunk and
	// link every live chunk to the experiences it was built from.
	memID := rr.ID
	if live := s.liveNoteMemories(ctx, db, m.Namespace, rr.NoteID); len(live) > 0 {
		memID = live[0]
		for _, id := range live {
			s.linkDerived(ctx, db, m.Namespace, DerivedMemory, id, "consolidation", ids)
		}
	}
	if _, err := db.ExecContext(ctx, `
		UPDATE public.mental_models
		   SET memory_id = $3::uuid, content_hash = $4, content = $7, version = version + 1, source_count = $5, engine = $6, refreshed_at = now()
		 WHERE namespace = $1 AND name = $2`, m.Namespace, m.Name, memID, hash, len(exps), engine, text); err != nil {
		return nil, err
	}
	res.Changed, res.Version, res.MemoryID = true, m.Version+1, memID
	return res, nil
}

// liveNoteMemories lists the live memories (chunks, in order) of a note.
func (s *Store) liveNoteMemories(ctx context.Context, db *sql.DB, ns, noteID string) []string {
	if noteID == "" {
		return nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id::text FROM memories
		 WHERE namespace = $1 AND source_kind = 'note' AND invalid_at IS NULL
		   AND source_ref LIKE $2
		 ORDER BY split_part(source_ref, '#', 2)::int`, ns, noteSourceRef+noteID+"#%")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// modelMemories is every live memory behind a model: its stored chunk and the
// other chunks of the same note (a long text is stored as several).
func (s *Store) modelMemories(ctx context.Context, db *sql.DB, ns, memoryID string) []string {
	if memoryID == "" {
		return nil
	}
	var ref string
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(source_ref,'') FROM memories WHERE id = $1::uuid AND namespace = $2`, memoryID, ns).Scan(&ref)
	if strings.HasPrefix(ref, noteSourceRef) {
		id, _, _ := strings.Cut(strings.TrimPrefix(ref, noteSourceRef), "#")
		if live := s.liveNoteMemories(ctx, db, ns, id); len(live) > 0 {
			return live
		}
	}
	return []string{memoryID}
}
