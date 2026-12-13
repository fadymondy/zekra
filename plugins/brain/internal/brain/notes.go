package brain

/*
Notes (Phase 1). A note is a markdown document living in a brain. It is the
source of truth for its own text; its memories are derived:

  - saving a note chunks "title + description + body" (noteChunks: split on
    markdown headings, then on paragraphs up to noteChunkMax runes, reusing
    chunkText; title and description lead every chunk) and retains
    every chunk through the ordinary write pipeline (Store.Retain) with
    source_kind='note', source_ref='note:<id>#<n>';
  - notes.chunk_hashes remembers the sha256 of what was retained at each index, so
    an edit re-retains only changed chunks (Retain supersedes the row with the
    same source_ref — the write-decision's UPDATE) and soft-invalidates chunks
    that no longer exist (the same invalid_at semantics as memory_forget);
  - memories are never hard-deleted. Deleting a note tombstones it and
    invalidates all of its memories; restoring re-retains them.

Indexing needs the embedder. When it is unavailable the note still saves; the
failed chunks keep an empty hash and index_error says why, so the next save (or
a restore) retries them.
*/

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	noteChunkMax = 1600
	noteMaxBody  = 1 << 20 // 1 MiB of markdown
	noteMaxTitle = 300
	// noteMaxDescription caps the one-line summary shown under a note's title
	// (runes, after trimming).
	noteMaxDescription = 500
	noteMaxTags        = 32
	noteSourceRef      = "note:"
)

var validNoteSource = map[string]bool{"web": true, "mobile": true, "desktop": true, "agent": true, "api": true}

// ErrConflict is an optimistic-concurrency failure (the note moved on).
var ErrConflict = errors.New("brain: version conflict")

// Note is the REST shape of a note. A tombstone carries Deleted=true and no body.
type Note struct {
	ID          string `json:"id"`
	Namespace   string `json:"namespace"`
	OwnerUserID string `json:"ownerUserId,omitempty"`
	Title       string `json:"title"`
	// Description is a short plain-text summary (<= noteMaxDescription runes).
	// Omitted when empty, so older clients and servers see no change.
	Description string   `json:"description,omitempty"`
	Body        string   `json:"body,omitempty"`
	Tags        []string `json:"tags"`
	Category    string   `json:"category"`
	// Appearance overrides (MH-308). Empty means "derive from Category",
	// which is how every note behaved before these existed.
	Icon       string     `json:"icon,omitempty"`
	Color      string     `json:"color,omitempty"`
	EntityID   string     `json:"entityId,omitempty"`
	Pinned     bool       `json:"pinned"`
	Archived   bool       `json:"archived"`
	Source     string     `json:"source"`
	Version    int        `json:"version"`
	Chunks     int        `json:"chunks"`
	Indexed    bool       `json:"indexed"`
	IndexError string     `json:"indexError,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	DeletedAt  *time.Time `json:"deletedAt,omitempty"`
	Deleted    bool       `json:"deleted"`
	OriginRef  string     `json:"originRef,omitempty"` // adopted document key (notes_adopt.go)
	// ModerationStatus is "" | disabled | removed (moderation.go). Only people who may see a moderated note ever get it.
	ModerationStatus string `json:"moderationStatus,omitempty"`
	chunkHashes      []string
	indexedVersion   int
}

// NoteVersion is one entry of a note's history.
type NoteVersion struct {
	Version      int       `json:"version"`
	Title        string    `json:"title"`
	Description  string    `json:"description,omitempty"`
	Body         string    `json:"body"`
	Tags         []string  `json:"tags"`
	Category     string    `json:"category,omitempty"`
	Pinned       bool      `json:"pinned"`
	Archived     bool      `json:"archived"`
	Deleted      bool      `json:"deleted"`
	Source       string    `json:"source"`
	AuthorUserID string    `json:"authorUserId,omitempty"`
	AuthorAgent  string    `json:"authorAgent,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
}

// NoteAuthor is who performed a write (for history + memory attribution).
type NoteAuthor struct {
	UserID string
	Agent  string
	Source string
}

// NotePatch is a partial update; nil fields are left unchanged.
type NotePatch struct {
	Title *string
	// Description follows the same presence rule as every other field: nil
	// leaves it alone, a pointer to "" clears it.
	Description *string
	Body        *string
	Tags        *[]string
	Pinned      *bool
	Archived    *bool
	Category    *string
	// Appearance overrides (MH-308); a pointer to "" clears one.
	Icon  *string
	Color *string
}

// --- chunking (pure) -----------------------------------------------------------

var headingRE = regexp.MustCompile(`(?m)^#{1,6}[ \t]+\S`)

// noteChunks turns a note into the texts that get retained. Sections start at
// markdown headings; each section is split on paragraphs by chunkText. The title
// (and the description, when there is one) leads every chunk so a chunk recalled
// on its own still says what it is from.
//
// An empty description yields exactly the chunks a note had before descriptions
// existed, so existing notes keep their chunk hashes and are not re-indexed.
func noteChunks(title, body string) []string { return noteChunksDescribed(title, "", body) }

// noteChunksDescribed is noteChunks with the note's description after the title.
func noteChunksDescribed(title, description, body string) []string {
	title = strings.TrimSpace(title)
	description = strings.TrimSpace(strings.ReplaceAll(description, "\r\n", "\n"))
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if body == "" && title == "" && description == "" {
		return nil
	}
	head := title
	if description != "" {
		if head != "" {
			head += "\n\n"
		}
		head += description
	}
	var sections []string
	locs := headingRE.FindAllStringIndex(body, -1)
	start := 0
	for _, l := range locs {
		if l[0] > start {
			sections = append(sections, body[start:l[0]])
		}
		start = l[0]
	}
	sections = append(sections, body[start:])

	budget := noteChunkMax - len([]rune(head)) - 2
	if budget < 400 {
		budget = 400
	}
	var out []string
	for _, sec := range sections {
		for _, c := range chunkText(sec, budget) {
			if c = strings.TrimSpace(c); c == "" {
				continue
			}
			if head != "" {
				c = head + "\n\n" + c
			}
			out = append(out, c)
		}
	}
	if len(out) == 0 && head != "" {
		out = []string{head}
	}
	return out
}

func chunkHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// chunkPlan is what an edit has to do to the memories.
type chunkPlan struct {
	Retain     []int // chunk indexes to (re-)retain
	Invalidate []int // old chunk indexes that no longer exist
}

// planChunkSync compares what was retained (old hashes, "" = never indexed) with
// the new chunk hashes, index by index.
func planChunkSync(old, next []string) chunkPlan {
	var p chunkPlan
	for i, h := range next {
		if i >= len(old) || old[i] == "" || old[i] != h {
			p.Retain = append(p.Retain, i)
		}
	}
	for i := len(next); i < len(old); i++ {
		p.Invalidate = append(p.Invalidate, i)
	}
	return p
}

func noteRef(id string, n int) string { return noteSourceRef + id + "#" + strconv.Itoa(n) }

// --- validation ----------------------------------------------------------------

func cleanTags(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range in {
		t = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#"))
		if t == "" || len(t) > 64 || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
		if len(out) == noteMaxTags {
			break
		}
	}
	return out
}

// cleanNoteDescription trims a description the way titles are trimmed.
func cleanNoteDescription(d string) string { return strings.TrimSpace(d) }

// validateNoteDescription bounds the (already trimmed) description. It is a
// sibling of validateNote rather than a parameter of it because only create and
// update ever change a description; every other write path leaves it as stored.
func validateNoteDescription(d string) error {
	if len([]rune(d)) > noteMaxDescription {
		return fmt.Errorf("%w: description is longer than %d characters", ErrInvalidInput, noteMaxDescription)
	}
	return nil
}

func validateNote(title, body string) error {
	if len([]rune(title)) > noteMaxTitle {
		return fmt.Errorf("%w: title is longer than %d characters", ErrInvalidInput, noteMaxTitle)
	}
	if len(body) > noteMaxBody {
		return fmt.Errorf("%w: body is larger than 1 MiB", ErrInvalidInput)
	}
	if strings.TrimSpace(title) == "" && strings.TrimSpace(body) == "" {
		return fmt.Errorf("%w: a note needs a title or a body", ErrInvalidInput)
	}
	return nil
}

// --- store ---------------------------------------------------------------------

const noteCols = `id::text, namespace, COALESCE(owner_user_id,''), title, body, tags, pinned, archived,
	source, version, chunk_hashes, indexed_version, COALESCE(index_error,''), created_at, updated_at, deleted_at,
	category, COALESCE(entity_id::text,''), COALESCE(origin_ref,''), COALESCE(icon,''), COALESCE(color,''),
	COALESCE(description,''), COALESCE(moderation_status,'')`

type rowScanner interface{ Scan(dest ...any) error }

func scanNote(row rowScanner) (*Note, error) {
	var n Note
	var tags, hashes stringArray
	var deleted sql.NullTime
	if err := row.Scan(&n.ID, &n.Namespace, &n.OwnerUserID, &n.Title, &n.Body, &tags, &n.Pinned, &n.Archived,
		&n.Source, &n.Version, &hashes, &n.indexedVersion, &n.IndexError, &n.CreatedAt, &n.UpdatedAt, &deleted,
		&n.Category, &n.EntityID, &n.OriginRef, &n.Icon, &n.Color, &n.Description, &n.ModerationStatus); err != nil {
		return nil, err
	}
	n.Tags = []string(tags)
	if n.Tags == nil {
		n.Tags = []string{}
	}
	n.chunkHashes = []string(hashes)
	n.Chunks = len(n.chunkHashes)
	n.Indexed = n.indexedVersion == n.Version && n.IndexError == ""
	if deleted.Valid {
		n.DeletedAt = &deleted.Time
		n.Deleted = true
	}
	return &n, nil
}

// GetNote loads a note (tombstones included).
func (s *Store) GetNote(ctx context.Context, id string) (*Note, error) {
	if !uuidRE.MatchString(id) {
		return nil, ErrNotFound
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	n, err := scanNote(db.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return n, err
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// NoteInput is a new note.
type NoteInput struct {
	Namespace   string
	Title       string
	Description string // trimmed; <= noteMaxDescription runes
	Body        string
	Tags        []string
	Pinned      bool
	Category    string // entity type of the note's graph node; "" = "note"
	// EntityID attaches the note to an existing graph entity instead of minting
	// one (open-an-entity-as-a-note). The entity must not already be a note's:
	// that returns ErrEntityHasNote.
	EntityID string
}

// CreateNote inserts a note (version 1), records its history, makes it a graph
// node and indexes it.
func (s *Store) CreateNote(ctx context.Context, in NoteInput, by NoteAuthor) (*Note, error) {
	if in.Namespace == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidInput)
	}
	if err := validateNote(in.Title, in.Body); err != nil {
		return nil, err
	}
	in.Description = cleanNoteDescription(in.Description)
	if err := validateNoteDescription(in.Description); err != nil {
		return nil, err
	}
	cat, err := noteCategory(in.Category)
	if err != nil {
		return nil, err
	}
	src := by.Source
	if !validNoteSource[src] {
		src = "api"
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if in.EntityID != "" {
		// Lock the entity so two "open as note" clicks create one note.
		var ns, key string
		err := tx.QueryRowContext(ctx, `SELECT namespace, COALESCE(natural_key,'') FROM entities WHERE id=$1 FOR UPDATE`,
			in.EntityID).Scan(&ns, &key)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && ns != in.Namespace) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(key, noteSourceRef) {
			return nil, ErrEntityHasNote
		}
	}
	n, err := scanNote(tx.QueryRowContext(ctx, `
		INSERT INTO notes (namespace, owner_user_id, title, body, tags, pinned, source, category, entity_id, description)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+noteCols,
		in.Namespace, nullStr(by.UserID), strings.TrimSpace(in.Title), in.Body, stringArray(cleanTags(in.Tags)),
		in.Pinned, src, cat, nullStr(in.EntityID), in.Description))
	if err != nil {
		return nil, err
	}
	if err := syncNoteGraph(ctx, tx, n); err != nil {
		return nil, err
	}
	if err := insertNoteVersion(ctx, tx, n, by); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.indexNote(ctx, n, by)
	s.linkNoteMemories(ctx, n)
	return n, nil
}

func insertNoteVersion(ctx context.Context, tx *sql.Tx, n *Note, by NoteAuthor) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO note_versions (note_id, version, title, body, tags, pinned, archived, deleted, source, author_user_id, author_agent, category, description)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (note_id, version) DO NOTHING`,
		n.ID, n.Version, n.Title, n.Body, stringArray(n.Tags), n.Pinned, n.Archived, n.Deleted, n.Source,
		nullStr(by.UserID), nullStr(by.Agent), n.Category, n.Description)
	return err
}

// UpdateNote applies a patch. expectVersion > 0 enables optimistic concurrency:
// a mismatch returns ErrConflict together with the current server copy.
func (s *Store) UpdateNote(ctx context.Context, id string, expectVersion int, p NotePatch, by NoteAuthor) (*Note, error) {
	return s.mutateNote(ctx, id, expectVersion, by, func(n *Note) error {
		if n.Deleted {
			return ErrNotFound
		}
		if p.Title != nil {
			n.Title = strings.TrimSpace(*p.Title)
		}
		if p.Description != nil {
			n.Description = cleanNoteDescription(*p.Description)
			if err := validateNoteDescription(n.Description); err != nil {
				return err
			}
		}
		if p.Body != nil {
			n.Body = *p.Body
		}
		if p.Tags != nil {
			n.Tags = cleanTags(*p.Tags)
		}
		if p.Pinned != nil {
			n.Pinned = *p.Pinned
		}
		if p.Category != nil {
			c, err := noteCategory(*p.Category)
			if err != nil {
				return err
			}
			n.Category = c
		}
		// Appearance overrides (MH-308). Already validated in the handler; a
		// pointer to "" is meaningful here and clears the override.
		if p.Icon != nil {
			n.Icon = *p.Icon
		}
		if p.Color != nil {
			n.Color = *p.Color
		}
		if p.Archived != nil {
			n.Archived = *p.Archived
		}
		return validateNote(n.Title, n.Body)
	})
}

// AppendNote appends markdown to a note's body (a new paragraph).
func (s *Store) AppendNote(ctx context.Context, id, text string, by NoteAuthor) (*Note, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("%w: text is required", ErrInvalidInput)
	}
	return s.mutateNote(ctx, id, 0, by, func(n *Note) error {
		if n.Deleted {
			return ErrNotFound
		}
		if strings.TrimSpace(n.Body) == "" {
			n.Body = text
		} else {
			n.Body = strings.TrimRight(n.Body, "\n") + "\n\n" + text
		}
		return validateNote(n.Title, n.Body)
	})
}

// DeleteNote tombstones a note and invalidates its memories.
func (s *Store) DeleteNote(ctx context.Context, id string, expectVersion int, by NoteAuthor) (*Note, error) {
	return s.mutateNote(ctx, id, expectVersion, by, func(n *Note) error {
		if n.Deleted {
			return ErrNotFound
		}
		now := time.Now().UTC()
		n.Deleted, n.DeletedAt = true, &now
		return nil
	})
}

// RestoreNote undeletes a tombstoned note and/or reverts it to an earlier
// version (version <= 0 = keep the current content). Either way it is a new
// version, so history is append-only.
func (s *Store) RestoreNote(ctx context.Context, id string, version int, by NoteAuthor) (*Note, error) {
	var old *NoteVersion
	if version > 0 {
		vs, err := s.NoteVersions(ctx, id)
		if err != nil {
			return nil, err
		}
		for i := range vs {
			if vs[i].Version == version {
				old = &vs[i]
			}
		}
		if old == nil {
			return nil, fmt.Errorf("%w: no version %d", ErrNotFound, version)
		}
	}
	return s.mutateNote(ctx, id, 0, by, func(n *Note) error {
		if old == nil && !n.Deleted {
			return fmt.Errorf("%w: the note is not deleted; pass a version to revert to", ErrInvalidInput)
		}
		n.Deleted, n.DeletedAt = false, nil
		if old != nil {
			n.Title, n.Body, n.Tags, n.Pinned, n.Archived = old.Title, old.Body, old.Tags, old.Pinned, old.Archived
			// Versions recorded before descriptions existed carry '' — which is
			// what the note had then, so restoring one clears it (unlike category,
			// which every note always had and so NULL there means "unknown").
			n.Description = old.Description
			if old.Category != "" {
				n.Category = old.Category
			}
		}
		return nil
	})
}

// mutateNote is the single write path after creation: lock, check the version,
// apply, bump the version, record history, then reconcile the memories.
func (s *Store) mutateNote(ctx context.Context, id string, expectVersion int, by NoteAuthor, apply func(*Note) error) (*Note, error) {
	if !uuidRE.MatchString(id) {
		return nil, ErrNotFound
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	cur, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=$1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if expectVersion > 0 && expectVersion != cur.Version {
		return cur, ErrConflict
	}
	wasDeleted := cur.Deleted
	prevHashes := cur.chunkHashes
	next := *cur
	if err := apply(&next); err != nil {
		return nil, err
	}
	next.Version = cur.Version + 1
	if validNoteSource[by.Source] {
		next.Source = by.Source
	}
	var deletedAt any
	if next.Deleted {
		deletedAt = *next.DeletedAt
	}
	hashes := prevHashes
	if next.Deleted {
		hashes = nil // its memories are invalidated below
	}
	updated, err := scanNote(tx.QueryRowContext(ctx, `
		UPDATE notes SET title=$2, body=$3, tags=$4, pinned=$5, archived=$6, source=$7, version=$8,
		       deleted_at=$9, chunk_hashes=$10, category=$11, icon=$12, color=$13, description=$14,
		       updated_at=clock_timestamp()
		WHERE id=$1 RETURNING `+noteCols,
		id, next.Title, next.Body, stringArray(next.Tags), next.Pinned, next.Archived, next.Source, next.Version,
		deletedAt, stringArray(nonNil(hashes)), next.Category, next.Icon, next.Color, next.Description))
	if err != nil {
		return nil, err
	}
	if err := syncNoteGraph(ctx, tx, updated); err != nil {
		return nil, err
	}
	if err := insertNoteVersion(ctx, tx, updated, by); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	switch {
	case updated.Deleted:
		s.invalidateNoteMemories(ctx, updated.Namespace, updated.ID, 0, "note deleted")
		s.setNoteIndex(ctx, updated, nil, "")
	case wasDeleted:
		updated.chunkHashes = nil // everything was invalidated on delete
		s.indexNote(ctx, updated, by)
	default:
		s.indexNote(ctx, updated, by)
	}
	s.linkNoteMemories(ctx, updated)
	return updated, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// indexNote reconciles a note's memories with its current text. Best-effort per
// chunk; the outcome is written to chunk_hashes / indexed_version / index_error.
func (s *Store) indexNote(ctx context.Context, n *Note, by NoteAuthor) {
	ctx = context.WithoutCancel(ctx) // a client hanging up must not leave half an index
	chunks := noteChunksDescribed(n.Title, n.Description, n.Body)
	hashes := make([]string, len(chunks))
	for i, c := range chunks {
		hashes[i] = chunkHash(c)
	}
	plan := planChunkSync(n.chunkHashes, hashes)

	stored := make([]string, len(chunks))
	copy(stored, hashes)
	var firstErr error
	agent := by.Agent
	if agent == "" && by.UserID != "" {
		agent = "user:" + by.UserID
	}
	for _, i := range plan.Retain {
		in := MemoryInput{
			Namespace:    n.Namespace,
			Content:      chunks[i],
			SourceKind:   "note",
			SourceRef:    noteRef(n.ID, i),
			OwnerAgentID: agent,
			MemoryType:   "semantic",
			Network:      "fact",
			Metadata: map[string]any{
				"type": "note", "noteId": n.ID, "chunk": i, "chunks": len(chunks),
				"title": n.Title, "tags": n.Tags, "noteVersion": n.Version,
			},
		}
		if n.Description != "" {
			in.Metadata["description"] = n.Description
		}
		_, err := s.Retain(ctx, in)
		if err != nil {
			stored[i] = "" // retried on the next save
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if len(plan.Invalidate) > 0 {
		s.invalidateNoteMemories(ctx, n.Namespace, n.ID, len(chunks), "note chunk removed")
	}
	msg := ""
	if firstErr != nil {
		msg = firstErr.Error()
	}
	s.setNoteIndex(ctx, n, stored, msg)
}

func (s *Store) setNoteIndex(ctx context.Context, n *Note, hashes []string, errMsg string) {
	db, err := s.db(ctx)
	if err != nil {
		return
	}
	_, _ = db.ExecContext(context.WithoutCancel(ctx), `
		UPDATE notes SET chunk_hashes=$2, indexed_version=$3, index_error=$4 WHERE id=$1 AND version=$3`,
		n.ID, stringArray(nonNil(hashes)), n.Version, nullStr(errMsg))
	n.chunkHashes = hashes
	n.Chunks = len(hashes)
	n.indexedVersion = n.Version
	n.IndexError = errMsg
	n.Indexed = errMsg == ""
}

// invalidateNoteMemories soft-invalidates the note's live memories whose chunk
// index is >= from (from=0: all of them) — memory_forget semantics, never a
// hard delete.
func (s *Store) invalidateNoteMemories(ctx context.Context, ns, id string, from int, reason string) int {
	db, err := s.db(ctx)
	if err != nil {
		return 0
	}
	rows, err := db.QueryContext(context.WithoutCancel(ctx), `
		UPDATE memories
		   SET invalid_at = now(),
		       metadata = metadata || jsonb_build_object('forget_reason', $4::text)
		 WHERE namespace = $1 AND source_kind = 'note' AND invalid_at IS NULL
		   AND source_ref LIKE $2
		   AND split_part(source_ref, '#', 2) ~ '^[0-9]+$'
		   AND split_part(source_ref, '#', 2)::int >= $3
		RETURNING id::text`,
		ns, noteSourceRef+id+"#%", from, reason)
	if err != nil {
		return 0
	}
	var ids []string
	for rows.Next() {
		var mid string
		if rows.Scan(&mid) == nil {
			ids = append(ids, mid)
		}
	}
	rows.Close()
	if len(ids) > 0 {
		s.bumpEpoch(ns)
		s.event(ctx, db, "forget", ns, "", reason, nil, 0)
		// Whatever was derived from the removed text is now stale (derivations.go).
		s.markDependentsStale(ctx, db, ids, "invalidated")
	}
	return len(ids)
}

// NoteVersions lists a note's history, newest first.
func (s *Store) NoteVersions(ctx context.Context, id string) ([]NoteVersion, error) {
	out := []NoteVersion{}
	if !uuidRE.MatchString(id) {
		return out, ErrNotFound
	}
	db, err := s.db(ctx)
	if err != nil {
		return out, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT version, title, body, tags, pinned, archived, deleted, source,
		       COALESCE(author_user_id,''), COALESCE(author_agent,''), created_at, COALESCE(category,''),
		       COALESCE(description,'')
		FROM note_versions WHERE note_id=$1 ORDER BY version DESC LIMIT 500`, id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var v NoteVersion
		var tags stringArray
		if err := rows.Scan(&v.Version, &v.Title, &v.Body, &tags, &v.Pinned, &v.Archived, &v.Deleted, &v.Source,
			&v.AuthorUserID, &v.AuthorAgent, &v.CreatedAt, &v.Category, &v.Description); err != nil {
			return out, err
		}
		v.Tags = nonNil([]string(tags))
		out = append(out, v)
	}
	return out, rows.Err()
}

// NoteQuery is a list / search / sync request.
type NoteQuery struct {
	Namespaces []string // nil + All = every brain
	All        bool
	Q          string
	Tag        string
	Tags       []string // all must match (in addition to Tag)
	Pinned     bool     // pinned notes only
	Sort       string   // updated (default, pinned first) | created | title; ignored when syncing
	Category   string
	Since      *time.Time // incremental sync: changes (incl. tombstones) after this instant
	Archived   bool       // browse mode: include archived notes
	Limit      int
	Cursor     string
	// Viewer / SeeModerated: whose eyes the page is for (moderation.go). A moderated note a viewer may not see is left out
	// of a browse page and is a TOMBSTONE in a sync page, so a client deletes its copy.
	Viewer       string
	SeeModerated bool
}

// syncSafetyMargin is subtracted from the sync watermark (see ListNotes).
var syncSafetyMargin = 5 * time.Second

// NotePage is a page of notes.
type NotePage struct {
	Notes      []Note    `json:"notes"`
	NextCursor string    `json:"nextCursor,omitempty"`
	ServerTime time.Time `json:"serverTime"`
}

// encodeCursor / decodeCursor carry the (updated_at, id) keyset position.
func encodeCursor(t time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(t.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(c string) (time.Time, string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", false
	}
	ts, id, ok := strings.Cut(string(raw), "|")
	if !ok || !uuidRE.MatchString(id) {
		return time.Time{}, "", false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	return t, id, err == nil
}

// ListNotes browses (newest first, no tombstones) or, with Since, syncs (oldest
// change first, tombstones included, bodies of tombstones omitted).
func (s *Store) ListNotes(ctx context.Context, q NoteQuery) (*NotePage, error) {
	page := &NotePage{Notes: []Note{}, ServerTime: time.Now().UTC()}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	// The sync watermark comes from the DATABASE clock (updated_at is stamped
	// there), minus a safety margin: a write whose transaction began before this
	// instant but commits after it carries an earlier updated_at, and the margin
	// makes the next sync pick it up. Sync is therefore at-least-once — clients
	// dedupe by (id, version).
	var dbNow time.Time
	if err := db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		return nil, err
	}
	page.ServerTime = dbNow.Add(-syncSafetyMargin).UTC()
	if !q.All && len(q.Namespaces) == 0 {
		return page, nil
	}
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	var where []string
	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	if !q.All {
		where = append(where, "namespace = ANY("+arg(stringArray(q.Namespaces))+")")
	}
	if q.Q != "" {
		p := arg("%" + escapeLike(q.Q) + "%")
		where = append(where, "(title ILIKE "+p+" OR description ILIKE "+p+" OR body ILIKE "+p+")")
	}
	if q.Category != "" {
		where = append(where, "category = "+arg(q.Category))
	}
	if tags := noteTagFilter(q.Tag, q.Tags); len(tags) > 0 {
		where = append(where, "tags @> "+arg(tags))
	}
	if q.Pinned {
		where = append(where, "pinned")
	}
	sync := q.Since != nil
	if sync {
		where = append(where, "updated_at > "+arg(*q.Since))
	} else {
		where = append(where, "deleted_at IS NULL")
		if !q.Archived {
			where = append(where, "NOT archived")
		}
		if !q.SeeModerated { // a moderated note is its author's and the moderators' only (moderation.go)
			where = append(where, "(moderation_status IS NULL OR (moderation_status = 'disabled' AND owner_user_id = "+arg(q.Viewer)+"))")
		}
	}
	sort := normalizeNoteSort(q.Sort)
	var order string
	if sync {
		if q.Cursor != "" {
			t, id, ok := decodeCursor(q.Cursor)
			if !ok {
				return nil, fmt.Errorf("%w: bad cursor", ErrInvalidInput)
			}
			where = append(where, "(updated_at, id) > ("+arg(t)+"::timestamptz, "+arg(id)+"::uuid)")
		}
		order = "updated_at ASC, id ASC"
	} else {
		// Keyset paging over the full sort key, so every page keeps the order
		// (pinned-first included) and no row is skipped or repeated.
		switch sort {
		case "created":
			order = "created_at DESC, id DESC"
		case "title":
			order = "lower(title) ASC, id ASC"
		default:
			order = "pinned DESC, updated_at DESC, id DESC"
		}
		if q.Cursor != "" {
			c, ok := decodeBrowseCursor(q.Cursor)
			if !ok || c.Sort != sort {
				return nil, fmt.Errorf("%w: bad cursor (it belongs to another sort)", ErrInvalidInput)
			}
			switch sort {
			case "created":
				where = append(where, "(created_at, id) < ("+arg(c.Time)+"::timestamptz, "+arg(c.ID)+"::uuid)")
			case "title":
				where = append(where, "(lower(title), id) > ("+arg(c.Key)+"::text, "+arg(c.ID)+"::uuid)")
			default:
				where = append(where, "(pinned, updated_at, id) < ("+arg(c.Pinned)+"::bool, "+arg(c.Time)+"::timestamptz, "+arg(c.ID)+"::uuid)")
			}
		}
	}
	query := `SELECT ` + noteCols + ` FROM notes WHERE ` + strings.Join(where, " AND ") +
		` ORDER BY ` + order + ` LIMIT ` + arg(q.Limit+1)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		if !noteSeenBy(n, q.Viewer, q.SeeModerated) {
			// sync: report it as deleted, so a client drops its copy (a browse page never selects it)
			t := n.UpdatedAt
			n.Deleted, n.DeletedAt = true, &t
			n.Title, n.Description, n.Tags, n.ModerationStatus = "", "", []string{}, ""
		}
		if n.Deleted {
			n.Body = ""
		}
		page.Notes = append(page.Notes, *n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(page.Notes) > q.Limit {
		page.Notes = page.Notes[:q.Limit]
		last := page.Notes[len(page.Notes)-1]
		if sync {
			page.NextCursor = encodeCursor(last.UpdatedAt, last.ID)
		} else {
			page.NextCursor = encodeBrowseCursor(sort, last)
		}
	} else if sync && len(page.Notes) > 0 {
		// The last page of a sync still hands back a cursor-equivalent watermark:
		// clients store serverTime as their next `since`.
		page.NextCursor = ""
	}
	return page, nil
}

// browseCursor is the keyset position of a browse page for one sort.
type browseCursor struct {
	Sort   string    `json:"s"`
	Pinned bool      `json:"p,omitempty"`
	Time   time.Time `json:"t,omitempty"`
	Key    string    `json:"k,omitempty"`
	ID     string    `json:"i"`
}

func encodeBrowseCursor(sort string, n Note) string {
	c := browseCursor{Sort: sort, ID: n.ID}
	switch sort {
	case "created":
		c.Time = n.CreatedAt
	case "title":
		c.Key = strings.ToLower(n.Title)
	default:
		c.Pinned, c.Time = n.Pinned, n.UpdatedAt
	}
	b, _ := json.Marshal(c)
	return "b" + base64.RawURLEncoding.EncodeToString(b)
}

func decodeBrowseCursor(s string) (browseCursor, bool) {
	var c browseCursor
	if !strings.HasPrefix(s, "b") {
		// A pre-sort cursor (updated_at|id, pin boost ignored): continue unpinned.
		t, id, ok := decodeCursor(s)
		return browseCursor{Sort: "updated", Time: t, ID: id}, ok
	}
	raw, err := base64.RawURLEncoding.DecodeString(s[1:])
	if err != nil || json.Unmarshal(raw, &c) != nil || !uuidRE.MatchString(c.ID) {
		return c, false
	}
	return c, true
}

// normalizeNoteSort maps a sort parameter to updated | created | title.
func normalizeNoteSort(s string) string {
	switch s {
	case "created", "title":
		return s
	}
	return "updated"
}

// noteTagFilter merges tag= and tags= into one de-duplicated set.
func noteTagFilter(tag string, tags []string) stringArray {
	out, seen := stringArray{}, map[string]bool{}
	for _, t := range append([]string{tag}, tags...) {
		if t = strings.TrimSpace(t); t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// TagCount is one tag and how many notes carry it.
type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

// NoteTags counts the tags of a brain's live notes (archived ones only when
// asked), most used first.
func (s *Store) NoteTags(ctx context.Context, ns string, archived bool) ([]TagCount, error) {
	out := []TagCount{}
	db, err := s.db(ctx)
	if err != nil {
		return out, err
	}
	q := `SELECT t, count(*) FROM notes, unnest(tags) AS t
	      WHERE namespace=$1 AND deleted_at IS NULL AND moderation_status IS NULL`
	if !archived {
		q += ` AND NOT archived`
	}
	q += ` GROUP BY t ORDER BY count(*) DESC, t ASC LIMIT 1000`
	rows, err := db.QueryContext(ctx, q, ns)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var tc TagCount
		if err := rows.Scan(&tc.Tag, &tc.Count); err != nil {
			return out, err
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// stringArray is a minimal Postgres text[] codec (no driver-specific helpers).
type stringArray []string

// Value renders the array literal: {"a","b"}.
func (a stringArray) Value() (any, error) {
	if a == nil {
		return "{}", nil
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, s := range a {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		b.WriteString(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), nil
}

// Scan parses a text[] literal.
func (a *stringArray) Scan(src any) error {
	var s string
	switch v := src.(type) {
	case nil:
		*a = nil
		return nil
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		return fmt.Errorf("stringArray: unsupported %T", src)
	}
	out, err := parsePGArray(s)
	*a = out
	return err
}

func parsePGArray(s string) ([]string, error) {
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, fmt.Errorf("stringArray: not an array literal")
	}
	s = s[1 : len(s)-1]
	out := []string{}
	if s == "" {
		return out, nil
	}
	var cur strings.Builder
	inQuote, quoted := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQuote && c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case c == '"':
			inQuote = !inQuote
			quoted = true
		case c == ',' && !inQuote:
			v := cur.String()
			if !quoted && v == "NULL" {
				v = ""
			}
			out = append(out, v)
			cur.Reset()
			quoted = false
		default:
			cur.WriteByte(c)
		}
	}
	v := cur.String()
	if !quoted && v == "NULL" {
		v = ""
	}
	out = append(out, v)
	return out, nil
}
